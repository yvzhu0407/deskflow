/*
 * Deskflow -- mouse and keyboard sharing utility
 * SPDX-FileCopyrightText: (C) 2026 Deskflow Developers
 * SPDX-License-Identifier: GPL-2.0-only WITH LicenseRef-OpenSSL-Exception
 */

#pragma once

#include <QByteArray>
#include <QHash>
#include <QList>
#include <QMultiHash>
#include <QObject>
#include <QPointer>
#include <QSet>
#include <QString>

#include <cstdint>

class QTcpServer;
class QTcpSocket;
class QTimer;

namespace deskflow::gui {

struct LocalPortEntry
{
  uint16_t port = 0;
  QString processName;
  bool shared = false;
  int activeTunnels = 0;
};

struct RemotePortEntry
{
  uint16_t port = 0;
  QString processName;
  bool listening = false;
  bool disconnectedByUser = false;
  QString errorText;
  int activeTunnels = 0;
};

class LocalhostBridge : public QObject
{
  Q_OBJECT

public:
  enum class Role
  {
    Disabled,
    Server,
    Client
  };

  explicit LocalhostBridge(QObject *parent = nullptr);
  ~LocalhostBridge() override;

  void configureServer(uint16_t corePort, const QString &bindInterface = QString());
  void configureClient(const QString &remoteHostList, uint16_t corePort);
  void stop();

  [[nodiscard]] Role role() const;
  [[nodiscard]] uint16_t bridgePort() const;
  [[nodiscard]] bool isControlConnected() const;
  [[nodiscard]] int connectedClientCount() const;
  [[nodiscard]] int activePortCount() const;

  // Server operations: scanned ports are display-only until explicitly shared
  void refreshLocalPorts();
  void setPortShared(uint16_t port, bool shared, const QString &manualLabel = QString());
  [[nodiscard]] QList<LocalPortEntry> serverPorts() const;

  // Client operations: shared ports auto-connect on arrival; client can disconnect/reconnect
  void setClientPortDisconnected(uint16_t port, bool disconnected);
  [[nodiscard]] QList<RemotePortEntry> clientPorts() const;

Q_SIGNALS:
  void stateChanged();

private:
  struct PendingIncoming
  {
    QByteArray buffer;
  };

  struct ClientListenerEntry
  {
    QString processName;
    QTcpServer *server = nullptr;
    QString errorText;
    int activeTunnels = 0;
  };

  static QHash<uint16_t, QString> scanSystemListeningPorts(uint16_t excludePort1, uint16_t excludePort2);
  static QString extractPrimaryHost(const QString &remoteHostList);
  void pipeSockets(QTcpSocket *a, QTcpSocket *b, uint16_t port, bool isServerSide);

  // Server side helpers
  void handleBridgeIncomingConnection();
  void processIncomingHeader(QTcpSocket *sock);
  void registerControlClient(QTcpSocket *sock);
  void startServerTunnel(QTcpSocket *tunnelSock, uint16_t port, const QByteArray &initialPayload);
  void broadcastSharedPorts();
  QByteArray buildPortsFrame() const;

  // Client side helpers
  void ensureControlConnection();
  void handleControlReadyRead();
  void applyRemotePortsFrame(const QString &payload);
  void syncClientListeners();
  void startClientLocalListener(uint16_t port, ClientListenerEntry &entry);
  void stopClientLocalListener(uint16_t port, ClientListenerEntry &entry);
  void closeTunnelsForPort(uint16_t port);

  Role m_role = Role::Disabled;
  uint16_t m_corePort = 24800;
  uint16_t m_bridgePort = 24801;
  QString m_bindInterface;
  QString m_remoteHost;

  QTimer *m_scanTimer = nullptr;
  QTimer *m_reconnectTimer = nullptr;
  QTimer *m_keepAliveTimer = nullptr;

  // Server state
  QTcpServer *m_bridgeServer = nullptr;
  QHash<QTcpSocket *, PendingIncoming> m_pendingSockets;
  QSet<QTcpSocket *> m_controlClients;
  QHash<uint16_t, QString> m_scannedPorts;
  QHash<uint16_t, QString> m_manualPorts;
  QSet<uint16_t> m_sharedPorts;
  QHash<uint16_t, int> m_serverTunnelCounts;

  // Client state
  QTcpSocket *m_controlSocket = nullptr;
  QByteArray m_controlReadBuffer;
  bool m_controlAuthenticated = false;
  QHash<uint16_t, QString> m_remoteSharedPorts;
  QSet<uint16_t> m_userDisconnectedPorts;
  QHash<uint16_t, ClientListenerEntry> m_clientListeners;

  // Active tunnel sockets grouped by port for instant teardown on unshare/disconnect
  QMultiHash<uint16_t, QPointer<QTcpSocket>> m_portTunnelSockets;
};

} // namespace deskflow::gui
