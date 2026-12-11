/*
 * Deskflow -- mouse and keyboard sharing utility
 * SPDX-FileCopyrightText: (C) 2026 Deskflow Developers
 * SPDX-License-Identifier: GPL-2.0-only WITH LicenseRef-OpenSSL-Exception
 */

#include "LocalhostBridge.h"

#include <QDebug>
#include <QHostAddress>
#include <QStringList>
#include <QTcpServer>
#include <QTcpSocket>
#include <QTimer>

#include <algorithm>
#include <memory>
#include <vector>

#if defined(Q_OS_MACOS)
#include <arpa/inet.h>
#include <libproc.h>
#include <netinet/in.h>
#include <netinet/tcp_fsm.h>
#include <sys/proc_info.h>
#include <sys/socket.h>
#elif defined(Q_OS_WIN)
#ifndef WIN32_LEAN_AND_MEAN
#define WIN32_LEAN_AND_MEAN
#endif
#ifndef NOMINMAX
#define NOMINMAX
#endif
#include <winsock2.h>
#include <ws2tcpip.h>
#include <iphlpapi.h>
#include <windows.h>
#include <QFileInfo>
#else
#include <QDir>
#include <QFile>
#endif

namespace deskflow::gui {

namespace {

constexpr int kScanIntervalMs = 2000;
constexpr int kReconnectIntervalMs = 3000;
constexpr int kKeepAliveIntervalMs = 10000;
constexpr int kMaxHeaderBytes = 256;
constexpr uint16_t kMinAutoScanPort = 1024;
constexpr uint16_t kMaxAutoScanPort = 49151;

bool isIgnoredSystemProcess(const QString &name)
{
  static const QSet<QString> kIgnored = {
      QStringLiteral("ControlCenter"),
      QStringLiteral("ControlCe"),
      QStringLiteral("rapportd"),
      QStringLiteral("mDNSResponder"),
      QStringLiteral("SystemUIServer"),
      QStringLiteral("WindowServer"),
      QStringLiteral("sharingd"),
      QStringLiteral("AirPlayXPCHelper"),
      QStringLiteral("deskflow"),
      QStringLiteral("Deskflow"),
      QStringLiteral("deskflow-core"),
      QStringLiteral("deskflow-daemon"),
      QStringLiteral("svchost.exe"),
      QStringLiteral("System"),
      QStringLiteral("lsass.exe"),
      QStringLiteral("wininit.exe"),
      QStringLiteral("services.exe"),
      QStringLiteral("spoolsv.exe"),
  };
  return kIgnored.contains(name);
}

} // namespace

LocalhostBridge::LocalhostBridge(QObject *parent)
    : QObject(parent),
      m_scanTimer(new QTimer(this)),
      m_reconnectTimer(new QTimer(this)),
      m_keepAliveTimer(new QTimer(this))
{
  m_scanTimer->setInterval(kScanIntervalMs);
  connect(m_scanTimer, &QTimer::timeout, this, &LocalhostBridge::refreshLocalPorts);

  m_reconnectTimer->setInterval(kReconnectIntervalMs);
  connect(m_reconnectTimer, &QTimer::timeout, this, &LocalhostBridge::ensureControlConnection);

  m_keepAliveTimer->setInterval(kKeepAliveIntervalMs);
  connect(m_keepAliveTimer, &QTimer::timeout, this, [this]() {
    if (m_role == Role::Server) {
      const QByteArray ping = QByteArrayLiteral("PING\n");
      for (QTcpSocket *client : std::as_const(m_controlClients)) {
        if (client->state() == QAbstractSocket::ConnectedState) {
          client->write(ping);
        }
      }
    } else if (m_role == Role::Client && m_controlSocket != nullptr &&
               m_controlSocket->state() == QAbstractSocket::ConnectedState) {
      m_controlSocket->write(QByteArrayLiteral("PING\n"));
    }
  });
}

LocalhostBridge::~LocalhostBridge()
{
  stop();
}

LocalhostBridge::Role LocalhostBridge::role() const
{
  return m_role;
}

uint16_t LocalhostBridge::bridgePort() const
{
  return m_bridgePort;
}

bool LocalhostBridge::isControlConnected() const
{
  return m_role == Role::Client && m_controlSocket != nullptr &&
         m_controlSocket->state() == QAbstractSocket::ConnectedState && m_controlAuthenticated;
}

int LocalhostBridge::connectedClientCount() const
{
  return static_cast<int>(m_controlClients.size());
}

int LocalhostBridge::activePortCount() const
{
  if (m_role == Role::Server) {
    return static_cast<int>(m_sharedPorts.size());
  }
  if (m_role == Role::Client) {
    int count = 0;
    for (auto it = m_clientListeners.cbegin(); it != m_clientListeners.cend(); ++it) {
      if (it.value().server != nullptr && it.value().server->isListening()) {
        ++count;
      }
    }
    return count;
  }
  return 0;
}

void LocalhostBridge::configureServer(uint16_t corePort, const QString &bindInterface)
{
  const uint16_t nextBridgePort = static_cast<uint16_t>(corePort + 1);
  if (m_role == Role::Server && m_bridgePort == nextBridgePort && m_bindInterface == bindInterface &&
      m_bridgeServer != nullptr && m_bridgeServer->isListening()) {
    return;
  }

  stop();
  m_role = Role::Server;
  m_corePort = corePort;
  m_bridgePort = nextBridgePort;
  m_bindInterface = bindInterface;

  m_bridgeServer = new QTcpServer(this);
  connect(m_bridgeServer, &QTcpServer::newConnection, this, &LocalhostBridge::handleBridgeIncomingConnection);

  QHostAddress bindAddr = QHostAddress::Any;
  if (!bindInterface.trimmed().isEmpty()) {
    QHostAddress parsed;
    if (parsed.setAddress(bindInterface.trimmed())) {
      bindAddr = parsed;
    }
  }

  if (!m_bridgeServer->listen(bindAddr, m_bridgePort)) {
    qWarning() << "[LocalhostBridge] failed to listen on port" << m_bridgePort << ":"
               << m_bridgeServer->errorString();
  }

  refreshLocalPorts();
  m_scanTimer->start();
  m_keepAliveTimer->start();
  Q_EMIT stateChanged();
}

void LocalhostBridge::configureClient(const QString &remoteHostList, uint16_t corePort)
{
  const QString primaryHost = extractPrimaryHost(remoteHostList);
  const uint16_t nextBridgePort = static_cast<uint16_t>(corePort + 1);

  if (m_role == Role::Client && m_remoteHost == primaryHost && m_bridgePort == nextBridgePort) {
    ensureControlConnection();
    return;
  }

  stop();
  m_role = Role::Client;
  m_corePort = corePort;
  m_bridgePort = nextBridgePort;
  m_remoteHost = primaryHost;

  if (!m_remoteHost.isEmpty()) {
    ensureControlConnection();
    m_reconnectTimer->start();
    m_keepAliveTimer->start();
  }
  Q_EMIT stateChanged();
}

void LocalhostBridge::stop()
{
  m_scanTimer->stop();
  m_reconnectTimer->stop();
  m_keepAliveTimer->stop();

  for (auto it = m_portTunnelSockets.begin(); it != m_portTunnelSockets.end(); ++it) {
    if (it.value() != nullptr) {
      it.value()->disconnect(this);
      it.value()->abort();
      it.value()->deleteLater();
    }
  }
  m_portTunnelSockets.clear();
  m_serverTunnelCounts.clear();

  for (QTcpSocket *client : std::as_const(m_controlClients)) {
    client->disconnect(this);
    client->disconnectFromHost();
    client->deleteLater();
  }
  m_controlClients.clear();

  for (auto it = m_pendingSockets.begin(); it != m_pendingSockets.end(); ++it) {
    QTcpSocket *sock = it.key();
    sock->disconnect(this);
    sock->abort();
    sock->deleteLater();
  }
  m_pendingSockets.clear();

  if (m_bridgeServer != nullptr) {
    m_bridgeServer->close();
    m_bridgeServer->deleteLater();
    m_bridgeServer = nullptr;
  }

  if (m_controlSocket != nullptr) {
    m_controlSocket->disconnect(this);
    m_controlSocket->abort();
    m_controlSocket->deleteLater();
    m_controlSocket = nullptr;
  }
  m_controlReadBuffer.clear();
  m_controlAuthenticated = false;

  for (auto it = m_clientListeners.begin(); it != m_clientListeners.end(); ++it) {
    stopClientLocalListener(it.key(), it.value());
  }
  m_clientListeners.clear();
  m_remoteSharedPorts.clear();

  m_role = Role::Disabled;
  Q_EMIT stateChanged();
}

QString LocalhostBridge::extractPrimaryHost(const QString &remoteHostList)
{
  const QStringList parts = remoteHostList.split(QLatin1Char(','), Qt::SkipEmptyParts);
  if (parts.isEmpty()) {
    return QString();
  }
  QString first = parts.first().trimmed();
  if (first.startsWith(QLatin1Char('['))) {
    const qsizetype closeIdx = first.indexOf(QLatin1Char(']'));
    if (closeIdx > 1) {
      return first.mid(1, closeIdx - 1);
    }
  }
  const qsizetype colonCount = first.count(QLatin1Char(':'));
  if (colonCount == 1) {
    const qsizetype colonIdx = first.indexOf(QLatin1Char(':'));
    first = first.left(colonIdx);
  }
  return first.trimmed();
}

void LocalhostBridge::refreshLocalPorts()
{
  if (m_role != Role::Server) {
    return;
  }

  const QHash<uint16_t, QString> latest = scanSystemListeningPorts(m_corePort, m_bridgePort);
  bool changed = (latest != m_scannedPorts);
  m_scannedPorts = latest;

  // Automatically unshare scanned ports whose underlying local server stopped listening
  bool sharedChanged = false;
  for (auto it = m_sharedPorts.begin(); it != m_sharedPorts.end();) {
    const uint16_t port = *it;
    if (!m_scannedPorts.contains(port) && !m_manualPorts.contains(port)) {
      closeTunnelsForPort(port);
      it = m_sharedPorts.erase(it);
      sharedChanged = true;
      changed = true;
    } else {
      ++it;
    }
  }

  if (sharedChanged) {
    broadcastSharedPorts();
  }
  if (changed) {
    Q_EMIT stateChanged();
  }
}

void LocalhostBridge::setPortShared(uint16_t port, bool shared, const QString &manualLabel)
{
  if (port == 0 || port == m_corePort || port == m_bridgePort) {
    return;
  }

  bool changed = false;
  if (shared) {
    if (!m_scannedPorts.contains(port) && !m_manualPorts.contains(port)) {
      m_manualPorts.insert(port, manualLabel.isEmpty() ? QStringLiteral("manual") : manualLabel);
      changed = true;
    }
    if (!m_sharedPorts.contains(port)) {
      m_sharedPorts.insert(port);
      changed = true;
    }
  } else {
    if (m_sharedPorts.remove(port)) {
      closeTunnelsForPort(port);
      changed = true;
    }
    if (!m_scannedPorts.contains(port) && m_manualPorts.remove(port)) {
      changed = true;
    }
  }

  if (changed) {
    if (m_role == Role::Server) {
      broadcastSharedPorts();
    }
    Q_EMIT stateChanged();
  }
}

QList<LocalPortEntry> LocalhostBridge::serverPorts() const
{
  QSet<uint16_t> allPorts;
  for (auto it = m_scannedPorts.cbegin(); it != m_scannedPorts.cend(); ++it) {
    allPorts.insert(it.key());
  }
  for (auto it = m_manualPorts.cbegin(); it != m_manualPorts.cend(); ++it) {
    allPorts.insert(it.key());
  }

  QList<uint16_t> sortedPorts = allPorts.values();
  std::sort(sortedPorts.begin(), sortedPorts.end());

  QList<LocalPortEntry> entries;
  entries.reserve(sortedPorts.size());
  for (uint16_t port : sortedPorts) {
    LocalPortEntry item;
    item.port = port;
    item.processName = m_scannedPorts.value(port, m_manualPorts.value(port, QStringLiteral("local")));
    item.shared = m_sharedPorts.contains(port);
    item.activeTunnels = m_serverTunnelCounts.value(port, 0);
    entries.append(item);
  }
  return entries;
}

void LocalhostBridge::setClientPortDisconnected(uint16_t port, bool disconnected)
{
  bool changed = false;
  if (disconnected) {
    if (!m_userDisconnectedPorts.contains(port)) {
      m_userDisconnectedPorts.insert(port);
      closeTunnelsForPort(port);
      changed = true;
    }
  } else {
    if (m_userDisconnectedPorts.remove(port)) {
      changed = true;
    }
  }

  if (changed) {
    if (m_role == Role::Client) {
      syncClientListeners();
    }
    Q_EMIT stateChanged();
  }
}

QList<RemotePortEntry> LocalhostBridge::clientPorts() const
{
  QList<uint16_t> sortedPorts = m_remoteSharedPorts.keys();
  std::sort(sortedPorts.begin(), sortedPorts.end());

  QList<RemotePortEntry> entries;
  entries.reserve(sortedPorts.size());
  for (uint16_t port : sortedPorts) {
    RemotePortEntry item;
    item.port = port;
    item.processName = m_remoteSharedPorts.value(port);
    item.disconnectedByUser = m_userDisconnectedPorts.contains(port);
    if (m_clientListeners.contains(port)) {
      const ClientListenerEntry &listener = m_clientListeners[port];
      item.listening = (listener.server != nullptr && listener.server->isListening());
      item.errorText = listener.errorText;
      item.activeTunnels = listener.activeTunnels;
    }
    entries.append(item);
  }
  return entries;
}

void LocalhostBridge::handleBridgeIncomingConnection()
{
  if (m_bridgeServer == nullptr) {
    return;
  }

  while (m_bridgeServer->hasPendingConnections()) {
    QTcpSocket *sock = m_bridgeServer->nextPendingConnection();
    if (sock == nullptr) {
      continue;
    }
    sock->setSocketOption(QAbstractSocket::LowDelayOption, 1);
    m_pendingSockets.insert(sock, PendingIncoming{});

    connect(sock, &QTcpSocket::readyRead, this, [this, sock]() { processIncomingHeader(sock); });
    connect(sock, &QTcpSocket::disconnected, this, [this, sock]() {
      if (m_pendingSockets.remove(sock)) {
        sock->deleteLater();
      }
    });
  }
}

void LocalhostBridge::processIncomingHeader(QTcpSocket *sock)
{
  auto it = m_pendingSockets.find(sock);
  if (it == m_pendingSockets.end()) {
    return;
  }

  it->buffer.append(sock->readAll());
  const qsizetype newlineIdx = it->buffer.indexOf('\n');
  if (newlineIdx < 0) {
    if (it->buffer.size() > kMaxHeaderBytes) {
      m_pendingSockets.erase(it);
      sock->abort();
      sock->deleteLater();
    }
    return;
  }

  const QByteArray headerLine = it->buffer.left(newlineIdx).trimmed();
  const QByteArray remainder = it->buffer.mid(newlineIdx + 1);
  m_pendingSockets.erase(it);
  sock->disconnect(this);

  if (headerLine == QByteArrayLiteral("DFBR CTRL 1")) {
    registerControlClient(sock);
    return;
  }

  if (headerLine.startsWith(QByteArrayLiteral("DFBR CONN "))) {
    bool ok = false;
    const uint portVal = QString::fromLatin1(headerLine.mid(10).trimmed()).toUInt(&ok);
    if (ok && portVal > 0 && portVal <= 65535 && m_sharedPorts.contains(static_cast<uint16_t>(portVal))) {
      startServerTunnel(sock, static_cast<uint16_t>(portVal), remainder);
      return;
    }
  }

  sock->abort();
  sock->deleteLater();
}

void LocalhostBridge::registerControlClient(QTcpSocket *sock)
{
  m_controlClients.insert(sock);
  connect(sock, &QTcpSocket::readyRead, this, [sock]() {
    while (sock->canReadLine()) {
      const QByteArray line = sock->readLine().trimmed();
      if (line == QByteArrayLiteral("PING")) {
        sock->write(QByteArrayLiteral("PONG\n"));
      }
    }
  });
  connect(sock, &QTcpSocket::disconnected, this, [this, sock]() {
    m_controlClients.remove(sock);
    sock->deleteLater();
    Q_EMIT stateChanged();
  });

  sock->write(QByteArrayLiteral("DFBR OK 1\n"));
  sock->write(buildPortsFrame());
  Q_EMIT stateChanged();
}

QByteArray LocalhostBridge::buildPortsFrame() const
{
  QList<uint16_t> sorted = m_sharedPorts.values();
  std::sort(sorted.begin(), sorted.end());

  QStringList items;
  items.reserve(sorted.size());
  for (uint16_t port : sorted) {
    QString proc = m_scannedPorts.value(port, m_manualPorts.value(port, QStringLiteral("service")));
    proc.replace(QLatin1Char(','), QLatin1Char('_'));
    proc.replace(QLatin1Char(':'), QLatin1Char('_'));
    proc.replace(QLatin1Char('\n'), QLatin1Char(' '));
    proc.replace(QLatin1Char('\r'), QLatin1Char(' '));
    items.append(QStringLiteral("%1:%2").arg(port).arg(proc));
  }
  return QStringLiteral("PORTS %1\n").arg(items.join(QLatin1Char(','))).toUtf8();
}

void LocalhostBridge::broadcastSharedPorts()
{
  const QByteArray frame = buildPortsFrame();
  for (QTcpSocket *client : std::as_const(m_controlClients)) {
    if (client->state() == QAbstractSocket::ConnectedState) {
      client->write(frame);
    }
  }
}

void LocalhostBridge::startServerTunnel(QTcpSocket *tunnelSock, uint16_t port, const QByteArray &initialPayload)
{
  auto *localTarget = new QTcpSocket(this);
  localTarget->setSocketOption(QAbstractSocket::LowDelayOption, 1);

  m_portTunnelSockets.insert(port, tunnelSock);
  m_portTunnelSockets.insert(port, localTarget);

  auto pendingBuf = std::make_shared<QByteArray>(initialPayload);
  auto triedIpv6Fallback = std::make_shared<bool>(false);

  connect(tunnelSock, &QTcpSocket::readyRead, localTarget, [tunnelSock, localTarget, pendingBuf]() {
    if (localTarget->state() == QAbstractSocket::ConnectedState) {
      localTarget->write(tunnelSock->readAll());
    } else {
      pendingBuf->append(tunnelSock->readAll());
    }
  });

  connect(localTarget, &QTcpSocket::connected, this, [this, tunnelSock, localTarget, pendingBuf, port]() {
    m_serverTunnelCounts[port] = m_serverTunnelCounts.value(port, 0) + 1;
    Q_EMIT stateChanged();

    if (!pendingBuf->isEmpty()) {
      localTarget->write(*pendingBuf);
      pendingBuf->clear();
    }
    tunnelSock->disconnect(localTarget);
    pipeSockets(tunnelSock, localTarget, port, true);
  });

  connect(
      localTarget, &QAbstractSocket::errorOccurred, this,
      [this, tunnelSock, localTarget, triedIpv6Fallback, port](QAbstractSocket::SocketError) {
        if (!*triedIpv6Fallback && localTarget->state() == QAbstractSocket::UnconnectedState) {
          *triedIpv6Fallback = true;
          localTarget->connectToHost(QHostAddress(QHostAddress::LocalHostIPv6), port);
          return;
        }
        m_portTunnelSockets.remove(port, tunnelSock);
        m_portTunnelSockets.remove(port, localTarget);
        tunnelSock->disconnectFromHost();
        tunnelSock->deleteLater();
        localTarget->deleteLater();
      }
  );

  connect(tunnelSock, &QTcpSocket::disconnected, localTarget, [this, tunnelSock, localTarget, port]() {
    if (localTarget->state() != QAbstractSocket::ConnectedState) {
      m_portTunnelSockets.remove(port, tunnelSock);
      m_portTunnelSockets.remove(port, localTarget);
      localTarget->abort();
      localTarget->deleteLater();
      tunnelSock->deleteLater();
    }
  });

  localTarget->connectToHost(QHostAddress(QHostAddress::LocalHost), port);
}

void LocalhostBridge::ensureControlConnection()
{
  if (m_role != Role::Client || m_remoteHost.isEmpty()) {
    return;
  }

  if (m_controlSocket != nullptr) {
    const auto st = m_controlSocket->state();
    if (st == QAbstractSocket::ConnectedState || st == QAbstractSocket::ConnectingState ||
        st == QAbstractSocket::HostLookupState) {
      return;
    }
    m_controlSocket->disconnect(this);
    m_controlSocket->deleteLater();
    m_controlSocket = nullptr;
  }

  m_controlReadBuffer.clear();
  m_controlAuthenticated = false;
  m_controlSocket = new QTcpSocket(this);
  m_controlSocket->setSocketOption(QAbstractSocket::LowDelayOption, 1);

  connect(m_controlSocket, &QTcpSocket::connected, this, [this]() {
    m_controlSocket->write(QByteArrayLiteral("DFBR CTRL 1\n"));
  });

  connect(m_controlSocket, &QTcpSocket::readyRead, this, &LocalhostBridge::handleControlReadyRead);

  connect(m_controlSocket, &QTcpSocket::disconnected, this, [this]() {
    m_controlAuthenticated = false;
    applyRemotePortsFrame(QString());
    Q_EMIT stateChanged();
  });

  m_controlSocket->connectToHost(m_remoteHost, m_bridgePort);
}

void LocalhostBridge::handleControlReadyRead()
{
  if (m_controlSocket == nullptr) {
    return;
  }

  m_controlReadBuffer.append(m_controlSocket->readAll());
  while (true) {
    const qsizetype idx = m_controlReadBuffer.indexOf('\n');
    if (idx < 0) {
      break;
    }
    const QByteArray rawLine = m_controlReadBuffer.left(idx).trimmed();
    m_controlReadBuffer.remove(0, idx + 1);

    if (rawLine == QByteArrayLiteral("DFBR OK 1")) {
      m_controlAuthenticated = true;
      Q_EMIT stateChanged();
    } else if (rawLine == QByteArrayLiteral("PING")) {
      m_controlSocket->write(QByteArrayLiteral("PONG\n"));
    } else if (rawLine == QByteArrayLiteral("PORTS")) {
      applyRemotePortsFrame(QString());
    } else if (rawLine.startsWith(QByteArrayLiteral("PORTS "))) {
      applyRemotePortsFrame(QString::fromUtf8(rawLine.mid(6).trimmed()));
    }
  }
}

void LocalhostBridge::applyRemotePortsFrame(const QString &payload)
{
  QHash<uint16_t, QString> nextRemote;
  if (!payload.isEmpty()) {
    const QStringList entries = payload.split(QLatin1Char(','), Qt::SkipEmptyParts);
    for (const QString &entry : entries) {
      const qsizetype colonIdx = entry.indexOf(QLatin1Char(':'));
      const QString portStr = (colonIdx >= 0) ? entry.left(colonIdx) : entry;
      const QString procName = (colonIdx >= 0) ? entry.mid(colonIdx + 1) : QStringLiteral("remote");
      bool ok = false;
      const uint portVal = portStr.toUInt(&ok);
      if (ok && portVal > 0 && portVal <= 65535) {
        nextRemote.insert(static_cast<uint16_t>(portVal), procName);
      }
    }
  }

  // Clear user-disconnect override for ports that were unshared by Server so re-sharing auto-connects
  for (auto it = m_userDisconnectedPorts.begin(); it != m_userDisconnectedPorts.end();) {
    if (!nextRemote.contains(*it)) {
      it = m_userDisconnectedPorts.erase(it);
    } else {
      ++it;
    }
  }

  m_remoteSharedPorts = nextRemote;
  syncClientListeners();
  Q_EMIT stateChanged();
}

void LocalhostBridge::syncClientListeners()
{
  // Remove listeners for ports no longer shared or manually disconnected by client user
  for (auto it = m_clientListeners.begin(); it != m_clientListeners.end();) {
    const uint16_t port = it.key();
    if (!m_remoteSharedPorts.contains(port) || m_userDisconnectedPorts.contains(port)) {
      closeTunnelsForPort(port);
      stopClientLocalListener(port, it.value());
      it = m_clientListeners.erase(it);
    } else {
      it.value().processName = m_remoteSharedPorts.value(port);
      ++it;
    }
  }

  // Auto-connect any newly shared port unless client user explicitly disconnected it
  for (auto it = m_remoteSharedPorts.cbegin(); it != m_remoteSharedPorts.cend(); ++it) {
    const uint16_t port = it.key();
    if (m_userDisconnectedPorts.contains(port)) {
      continue;
    }
    if (!m_clientListeners.contains(port)) {
      ClientListenerEntry entry;
      entry.processName = it.value();
      startClientLocalListener(port, entry);
      m_clientListeners.insert(port, entry);
    } else if (m_clientListeners[port].server == nullptr || !m_clientListeners[port].server->isListening()) {
      startClientLocalListener(port, m_clientListeners[port]);
    }
  }
}

void LocalhostBridge::startClientLocalListener(uint16_t port, ClientListenerEntry &entry)
{
  stopClientLocalListener(port, entry);

  auto *localServer = new QTcpServer(this);
  if (!localServer->listen(QHostAddress::LocalHost, port)) {
    entry.errorText = localServer->errorString();
    localServer->deleteLater();
    entry.server = nullptr;
    return;
  }

  entry.server = localServer;
  entry.errorText.clear();

  connect(localServer, &QTcpServer::newConnection, this, [this, localServer, port]() {
    while (localServer->hasPendingConnections()) {
      QTcpSocket *browserSock = localServer->nextPendingConnection();
      if (browserSock == nullptr) {
        continue;
      }
      browserSock->setSocketOption(QAbstractSocket::LowDelayOption, 1);

      auto *remoteTunnel = new QTcpSocket(this);
      remoteTunnel->setSocketOption(QAbstractSocket::LowDelayOption, 1);

      m_portTunnelSockets.insert(port, browserSock);
      m_portTunnelSockets.insert(port, remoteTunnel);

      auto earlyBuffer = std::make_shared<QByteArray>();
      connect(browserSock, &QTcpSocket::readyRead, remoteTunnel, [browserSock, remoteTunnel, earlyBuffer]() {
        if (remoteTunnel->state() == QAbstractSocket::ConnectedState) {
          remoteTunnel->write(browserSock->readAll());
        } else {
          earlyBuffer->append(browserSock->readAll());
        }
      });

      connect(remoteTunnel, &QTcpSocket::connected, this, [this, browserSock, remoteTunnel, earlyBuffer, port]() {
        if (m_clientListeners.contains(port)) {
          m_clientListeners[port].activeTunnels += 1;
          Q_EMIT stateChanged();
        }

        remoteTunnel->write(QStringLiteral("DFBR CONN %1\n").arg(port).toLatin1());
        if (!earlyBuffer->isEmpty()) {
          remoteTunnel->write(*earlyBuffer);
          earlyBuffer->clear();
        }
        browserSock->disconnect(remoteTunnel);
        pipeSockets(browserSock, remoteTunnel, port, false);
      });

      connect(
          remoteTunnel, &QAbstractSocket::errorOccurred, this,
          [this, browserSock, remoteTunnel, port](QAbstractSocket::SocketError) {
            if (remoteTunnel->state() != QAbstractSocket::ConnectedState) {
              m_portTunnelSockets.remove(port, browserSock);
              m_portTunnelSockets.remove(port, remoteTunnel);
              browserSock->disconnectFromHost();
              browserSock->deleteLater();
              remoteTunnel->deleteLater();
            }
          }
      );

      connect(browserSock, &QTcpSocket::disconnected, remoteTunnel, [this, browserSock, remoteTunnel, port]() {
        if (remoteTunnel->state() != QAbstractSocket::ConnectedState) {
          m_portTunnelSockets.remove(port, browserSock);
          m_portTunnelSockets.remove(port, remoteTunnel);
          remoteTunnel->abort();
          remoteTunnel->deleteLater();
          browserSock->deleteLater();
        }
      });

      remoteTunnel->connectToHost(m_remoteHost, m_bridgePort);
    }
  });
}

void LocalhostBridge::stopClientLocalListener(uint16_t port, ClientListenerEntry &entry)
{
  (void)port;
  if (entry.server != nullptr) {
    entry.server->close();
    entry.server->deleteLater();
    entry.server = nullptr;
  }
  entry.activeTunnels = 0;
}

void LocalhostBridge::closeTunnelsForPort(uint16_t port)
{
  const QList<QPointer<QTcpSocket>> sockets = m_portTunnelSockets.values(port);
  m_portTunnelSockets.remove(port);
  for (const QPointer<QTcpSocket> &sock : sockets) {
    if (sock != nullptr) {
      sock->disconnect(this);
      sock->abort();
      sock->deleteLater();
    }
  }
  m_serverTunnelCounts.remove(port);
  if (m_clientListeners.contains(port)) {
    m_clientListeners[port].activeTunnels = 0;
  }
}

void LocalhostBridge::pipeSockets(QTcpSocket *a, QTcpSocket *b, uint16_t port, bool isServerSide)
{
  auto cleaned = std::make_shared<bool>(false);
  auto cleanup = [this, a, b, port, isServerSide, cleaned]() {
    if (*cleaned) {
      return;
    }
    *cleaned = true;

    m_portTunnelSockets.remove(port, a);
    m_portTunnelSockets.remove(port, b);

    if (isServerSide) {
      const int cur = m_serverTunnelCounts.value(port, 0);
      if (cur <= 1) {
        m_serverTunnelCounts.remove(port);
      } else {
        m_serverTunnelCounts[port] = cur - 1;
      }
    } else if (m_clientListeners.contains(port)) {
      m_clientListeners[port].activeTunnels = (std::max)(0, m_clientListeners[port].activeTunnels - 1);
    }

    if (a->state() != QAbstractSocket::UnconnectedState) {
      a->disconnectFromHost();
    }
    if (b->state() != QAbstractSocket::UnconnectedState) {
      b->disconnectFromHost();
    }
    a->deleteLater();
    b->deleteLater();
    Q_EMIT stateChanged();
  };

  connect(a, &QTcpSocket::readyRead, b, [a, b]() {
    if (b->state() == QAbstractSocket::ConnectedState) {
      b->write(a->readAll());
    }
  });
  connect(b, &QTcpSocket::readyRead, a, [a, b]() {
    if (a->state() == QAbstractSocket::ConnectedState) {
      a->write(b->readAll());
    }
  });

  connect(a, &QTcpSocket::disconnected, this, [b, cleanup]() {
    if (b->bytesToWrite() > 0 && b->state() == QAbstractSocket::ConnectedState) {
      b->flush();
    }
    cleanup();
  });
  connect(b, &QTcpSocket::disconnected, this, [a, cleanup]() {
    if (a->bytesToWrite() > 0 && a->state() == QAbstractSocket::ConnectedState) {
      a->flush();
    }
    cleanup();
  });
}

QHash<uint16_t, QString> LocalhostBridge::scanSystemListeningPorts(uint16_t excludePort1, uint16_t excludePort2)
{
  QHash<uint16_t, QString> result;

#if defined(Q_OS_MACOS)
  const int pidBytes = proc_listpids(PROC_ALL_PIDS, 0, nullptr, 0);
  if (pidBytes <= 0) {
    return result;
  }

  std::vector<pid_t> pids(static_cast<size_t>(pidBytes) / sizeof(pid_t) + 16, 0);
  const int actualPidBytes = proc_listpids(PROC_ALL_PIDS, 0, pids.data(), static_cast<int>(pids.size() * sizeof(pid_t)));
  if (actualPidBytes <= 0) {
    return result;
  }

  const size_t pidCount = static_cast<size_t>(actualPidBytes) / sizeof(pid_t);
  for (size_t i = 0; i < pidCount; ++i) {
    const pid_t pid = pids[i];
    if (pid <= 0) {
      continue;
    }

    char nameBuf[PROC_PIDPATHINFO_MAXSIZE] = {};
    if (proc_name(pid, nameBuf, sizeof(nameBuf)) <= 0) {
      continue;
    }
    const QString procName = QString::fromUtf8(nameBuf);
    if (isIgnoredSystemProcess(procName)) {
      continue;
    }

    const int fdBytes = proc_pidinfo(pid, PROC_PIDLISTFDS, 0, nullptr, 0);
    if (fdBytes <= 0) {
      continue;
    }

    std::vector<proc_fdinfo> fds(static_cast<size_t>(fdBytes) / sizeof(proc_fdinfo) + 8);
    const int actualFdBytes =
        proc_pidinfo(pid, PROC_PIDLISTFDS, 0, fds.data(), static_cast<int>(fds.size() * sizeof(proc_fdinfo)));
    if (actualFdBytes <= 0) {
      continue;
    }

    const size_t fdCount = static_cast<size_t>(actualFdBytes) / sizeof(proc_fdinfo);
    for (size_t j = 0; j < fdCount; ++j) {
      if (fds[j].proc_fdtype != PROX_FDTYPE_SOCKET) {
        continue;
      }

      socket_fdinfo sockInfo{};
      const int siBytes = proc_pidfdinfo(pid, fds[j].proc_fd, PROC_PIDFDSOCKETINFO, &sockInfo, sizeof(sockInfo));
      if (siBytes != static_cast<int>(sizeof(sockInfo))) {
        continue;
      }
      if (sockInfo.psi.soi_kind != SOCKINFO_TCP) {
        continue;
      }
      if (sockInfo.psi.soi_proto.pri_tcp.tcpsi_state != TSI_S_LISTEN) {
        continue;
      }

      const int rawLocalPort = sockInfo.psi.soi_proto.pri_tcp.tcpsi_ini.insi_lport;
      const uint16_t port = ntohs(static_cast<uint16_t>(rawLocalPort));
      if (port < kMinAutoScanPort || port > kMaxAutoScanPort) {
        continue;
      }
      if (port == excludePort1 || port == excludePort2) {
        continue;
      }
      if (!result.contains(port)) {
        result.insert(port, procName);
      }
    }
  }
#elif defined(Q_OS_WIN)
  auto queryFamily = [&](ULONG family) {
    DWORD size = 0;
    GetExtendedTcpTable(nullptr, &size, FALSE, family, TCP_TABLE_OWNER_PID_LISTENER, 0);
    if (size == 0) {
      return;
    }
    std::vector<BYTE> buffer(size);
    if (GetExtendedTcpTable(buffer.data(), &size, FALSE, family, TCP_TABLE_OWNER_PID_LISTENER, 0) != NO_ERROR) {
      return;
    }

    auto resolvePidName = [](DWORD pid) -> QString {
      if (pid == 0 || pid == 4) {
        return QStringLiteral("System");
      }
      HANDLE hProc = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, FALSE, pid);
      if (hProc == nullptr) {
        return QStringLiteral("pid-%1").arg(pid);
      }
      wchar_t pathBuf[MAX_PATH] = {};
      DWORD pathLen = MAX_PATH;
      QString baseName = QStringLiteral("pid-%1").arg(pid);
      if (QueryFullProcessImageNameW(hProc, 0, pathBuf, &pathLen)) {
        baseName = QFileInfo(QString::fromWCharArray(pathBuf, static_cast<qsizetype>(pathLen))).fileName();
      }
      CloseHandle(hProc);
      return baseName;
    };

    if (family == AF_INET) {
      const auto *table = reinterpret_cast<const MIB_TCPTABLE_OWNER_PID *>(buffer.data());
      for (DWORD i = 0; i < table->dwNumEntries; ++i) {
        const uint16_t port = ntohs(static_cast<u_short>(table->table[i].dwLocalPort));
        if (port < kMinAutoScanPort || port > kMaxAutoScanPort || port == excludePort1 || port == excludePort2) {
          continue;
        }
        if (!result.contains(port)) {
          const QString procName = resolvePidName(table->table[i].dwOwningPid);
          if (!isIgnoredSystemProcess(procName)) {
            result.insert(port, procName);
          }
        }
      }
    } else {
      const auto *table = reinterpret_cast<const MIB_TCP6TABLE_OWNER_PID *>(buffer.data());
      for (DWORD i = 0; i < table->dwNumEntries; ++i) {
        const uint16_t port = ntohs(static_cast<u_short>(table->table[i].dwLocalPort));
        if (port < kMinAutoScanPort || port > kMaxAutoScanPort || port == excludePort1 || port == excludePort2) {
          continue;
        }
        if (!result.contains(port)) {
          const QString procName = resolvePidName(table->table[i].dwOwningPid);
          if (!isIgnoredSystemProcess(procName)) {
            result.insert(port, procName);
          }
        }
      }
    }
  };
  queryFamily(AF_INET);
  queryFamily(AF_INET6);
#else
  for (const QString &procFile : {QStringLiteral("/proc/net/tcp"), QStringLiteral("/proc/net/tcp6")}) {
    QFile f(procFile);
    if (!f.open(QIODevice::ReadOnly | QIODevice::Text)) {
      continue;
    }
    const QList<QByteArray> lines = f.readAll().split('\n');
    for (qsizetype i = 1; i < lines.size(); ++i) {
      const QList<QByteArray> cols = lines[i].simplified().split(' ');
      if (cols.size() < 4 || cols[3] != QByteArrayLiteral("0A")) {
        continue;
      }
      const qsizetype colon = cols[1].lastIndexOf(':');
      if (colon < 0) {
        continue;
      }
      bool ok = false;
      const uint portVal = QString::fromLatin1(cols[1].mid(colon + 1)).toUInt(&ok, 16);
      if (!ok || portVal < kMinAutoScanPort || portVal > kMaxAutoScanPort) {
        continue;
      }
      const auto port = static_cast<uint16_t>(portVal);
      if (port != excludePort1 && port != excludePort2 && !result.contains(port)) {
        result.insert(port, QStringLiteral("listen"));
      }
    }
  }
#endif

  return result;
}

} // namespace deskflow::gui
