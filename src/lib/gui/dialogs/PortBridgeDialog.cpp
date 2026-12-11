/*
 * Deskflow -- mouse and keyboard sharing utility
 * SPDX-FileCopyrightText: (C) 2026 Deskflow Developers
 * SPDX-License-Identifier: GPL-2.0-only WITH LicenseRef-OpenSSL-Exception
 */

#include "PortBridgeDialog.h"

#include "gui/net/LocalhostBridge.h"

#include <QAbstractItemView>
#include <QDesktopServices>
#include <QHBoxLayout>
#include <QHeaderView>
#include <QIntValidator>
#include <QLabel>
#include <QLineEdit>
#include <QPushButton>
#include <QTableWidget>
#include <QTableWidgetItem>
#include <QUrl>
#include <QVBoxLayout>

namespace deskflow::gui {

PortBridgeDialog::PortBridgeDialog(LocalhostBridge *bridge, QWidget *parent)
    : QDialog(parent),
      m_bridge(bridge),
      m_statusLabel(new QLabel(this)),
      m_hintLabel(new QLabel(this)),
      m_table(new QTableWidget(0, 4, this)),
      m_manualRow(new QWidget(this)),
      m_manualPortEdit(new QLineEdit(this)),
      m_refreshButton(new QPushButton(QStringLiteral("Refresh"), this))
{
  setWindowTitle(QStringLiteral("Localhost Port Bridge"));
  resize(620, 380);

  auto *mainLayout = new QVBoxLayout(this);
  mainLayout->setContentsMargins(12, 12, 12, 12);
  mainLayout->setSpacing(8);

  auto *topRow = new QHBoxLayout();
  m_statusLabel->setWordWrap(true);
  topRow->addWidget(m_statusLabel, 1);
  topRow->addWidget(m_refreshButton, 0);
  mainLayout->addLayout(topRow);

  m_hintLabel->setWordWrap(true);
  mainLayout->addWidget(m_hintLabel);

  m_table->setSelectionMode(QAbstractItemView::NoSelection);
  m_table->setEditTriggers(QAbstractItemView::NoEditTriggers);
  m_table->setAlternatingRowColors(true);
  m_table->verticalHeader()->setVisible(false);
  m_table->horizontalHeader()->setSectionResizeMode(0, QHeaderView::ResizeToContents);
  m_table->horizontalHeader()->setSectionResizeMode(1, QHeaderView::ResizeToContents);
  m_table->horizontalHeader()->setSectionResizeMode(2, QHeaderView::Stretch);
  m_table->horizontalHeader()->setSectionResizeMode(3, QHeaderView::ResizeToContents);
  mainLayout->addWidget(m_table, 1);

  auto *manualLayout = new QHBoxLayout(m_manualRow);
  manualLayout->setContentsMargins(0, 0, 0, 0);
  auto *manualLbl = new QLabel(QStringLiteral("Custom port:"), m_manualRow);
  m_manualPortEdit->setValidator(new QIntValidator(1, 65535, m_manualPortEdit));
  m_manualPortEdit->setPlaceholderText(QStringLiteral("e.g. 5173"));
  m_manualPortEdit->setMaximumWidth(120);
  auto *manualBtn = new QPushButton(QStringLiteral("Share Port"), m_manualRow);
  manualLayout->addWidget(manualLbl);
  manualLayout->addWidget(m_manualPortEdit);
  manualLayout->addWidget(manualBtn);
  manualLayout->addStretch(1);
  mainLayout->addWidget(m_manualRow);

  connect(m_refreshButton, &QPushButton::clicked, this, [this]() {
    if (m_bridge != nullptr) {
      m_bridge->refreshLocalPorts();
    }
    refreshUi();
  });
  connect(manualBtn, &QPushButton::clicked, this, &PortBridgeDialog::handleManualShare);
  connect(m_manualPortEdit, &QLineEdit::returnPressed, this, &PortBridgeDialog::handleManualShare);

  if (m_bridge != nullptr) {
    connect(m_bridge, &LocalhostBridge::stateChanged, this, &PortBridgeDialog::refreshUi);
  }

  refreshUi();
}

void PortBridgeDialog::handleManualShare()
{
  if (m_bridge == nullptr) {
    return;
  }
  bool ok = false;
  const uint portVal = m_manualPortEdit->text().trimmed().toUInt(&ok);
  if (ok && portVal > 0 && portVal <= 65535) {
    m_bridge->setPortShared(static_cast<uint16_t>(portVal), true, QStringLiteral("manual"));
    m_manualPortEdit->clear();
  }
}

void PortBridgeDialog::refreshUi()
{
  if (m_bridge == nullptr) {
    return;
  }

  const auto currentRole = m_bridge->role();
  if (currentRole == LocalhostBridge::Role::Server) {
    m_refreshButton->setVisible(true);
    m_manualRow->setVisible(true);
    m_statusLabel->setText(
        QStringLiteral("Server Mode  |  Bridge Port: %1  |  Connected Clients: %2")
            .arg(m_bridge->bridgePort())
            .arg(m_bridge->connectedClientCount())
    );
    m_hintLabel->setText(
        QStringLiteral("Scanned local listening ports are display-only. Click Share to expose a port to the client's "
                       "localhost.")
    );
    populateServerTable();
  } else if (currentRole == LocalhostBridge::Role::Client) {
    m_refreshButton->setVisible(false);
    m_manualRow->setVisible(false);
    m_statusLabel->setText(
        m_bridge->isControlConnected()
            ? QStringLiteral("Client Mode  |  Connected to Server Bridge (Port %1)").arg(m_bridge->bridgePort())
            : QStringLiteral("Client Mode  |  Waiting for Server Bridge (Port %1)...").arg(m_bridge->bridgePort())
    );
    m_hintLabel->setText(
        QStringLiteral("Ports shared by the server connect automatically on localhost. You can disconnect any port "
                       "locally.")
    );
    populateClientTable();
  } else {
    m_refreshButton->setVisible(false);
    m_manualRow->setVisible(false);
    m_statusLabel->setText(QStringLiteral("Bridge Inactive (start Server or Client mode to enable localhost bridge)."));
    m_hintLabel->clear();
    m_table->setRowCount(0);
  }
}

void PortBridgeDialog::populateServerTable()
{
  m_table->setHorizontalHeaderLabels(
      {QStringLiteral("Local Port"), QStringLiteral("Process"), QStringLiteral("Status"), QStringLiteral("Action")}
  );

  const QList<LocalPortEntry> entries = m_bridge->serverPorts();
  m_table->setRowCount(static_cast<int>(entries.size()));

  for (int row = 0; row < static_cast<int>(entries.size()); ++row) {
    const LocalPortEntry &entry = entries[row];
    m_table->setItem(row, 0, new QTableWidgetItem(QStringLiteral("localhost:%1").arg(entry.port)));
    m_table->setItem(row, 1, new QTableWidgetItem(entry.processName));

    const QString statusText = entry.shared
                                   ? QStringLiteral("Shared (Active tunnels: %1)").arg(entry.activeTunnels)
                                   : QStringLiteral("Not shared");
    m_table->setItem(row, 2, new QTableWidgetItem(statusText));

    auto *btn = new QPushButton(entry.shared ? QStringLiteral("Unshare") : QStringLiteral("Share"), m_table);
    const uint16_t port = entry.port;
    const bool nextShare = !entry.shared;
    connect(btn, &QPushButton::clicked, this, [this, port, nextShare]() {
      if (m_bridge != nullptr) {
        m_bridge->setPortShared(port, nextShare);
      }
    });
    m_table->setCellWidget(row, 3, btn);
  }
}

void PortBridgeDialog::populateClientTable()
{
  m_table->setHorizontalHeaderLabels(
      {QStringLiteral("Localhost URL"), QStringLiteral("Server Process"), QStringLiteral("Status"),
       QStringLiteral("Action")}
  );

  const QList<RemotePortEntry> entries = m_bridge->clientPorts();
  m_table->setRowCount(static_cast<int>(entries.size()));

  for (int row = 0; row < static_cast<int>(entries.size()); ++row) {
    const RemotePortEntry &entry = entries[row];
    const QString urlText = QStringLiteral("http://localhost:%1").arg(entry.port);
    m_table->setItem(row, 0, new QTableWidgetItem(urlText));
    m_table->setItem(row, 1, new QTableWidgetItem(entry.processName));

    QString statusText;
    if (entry.disconnectedByUser) {
      statusText = QStringLiteral("Disconnected locally");
    } else if (entry.listening) {
      statusText = QStringLiteral("Connected (Active tunnels: %1)").arg(entry.activeTunnels);
    } else if (!entry.errorText.isEmpty()) {
      statusText = QStringLiteral("Port busy: %1").arg(entry.errorText);
    } else {
      statusText = QStringLiteral("Pending");
    }
    m_table->setItem(row, 2, new QTableWidgetItem(statusText));

    auto *actionBox = new QWidget(m_table);
    auto *actionLayout = new QHBoxLayout(actionBox);
    actionLayout->setContentsMargins(2, 2, 2, 2);
    actionLayout->setSpacing(4);

    if (entry.listening) {
      auto *openBtn = new QPushButton(QStringLiteral("Open"), actionBox);
      connect(openBtn, &QPushButton::clicked, this, [urlText]() { QDesktopServices::openUrl(QUrl(urlText)); });
      actionLayout->addWidget(openBtn);
    }

    const bool shouldReconnect = entry.disconnectedByUser || !entry.listening;
    auto *toggleBtn =
        new QPushButton(shouldReconnect ? QStringLiteral("Connect") : QStringLiteral("Disconnect"), actionBox);
    const uint16_t port = entry.port;
    connect(toggleBtn, &QPushButton::clicked, this, [this, port, shouldReconnect]() {
      if (m_bridge != nullptr) {
        m_bridge->setClientPortDisconnected(port, !shouldReconnect);
      }
    });
    actionLayout->addWidget(toggleBtn);

    m_table->setCellWidget(row, 3, actionBox);
  }
}

} // namespace deskflow::gui
