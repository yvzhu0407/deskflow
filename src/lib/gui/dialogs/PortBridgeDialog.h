/*
 * Deskflow -- mouse and keyboard sharing utility
 * SPDX-FileCopyrightText: (C) 2026 Deskflow Developers
 * SPDX-License-Identifier: GPL-2.0-only WITH LicenseRef-OpenSSL-Exception
 */

#pragma once

#include <QDialog>

class QLabel;
class QLineEdit;
class QPushButton;
class QTableWidget;
class QWidget;

namespace deskflow::gui {

class LocalhostBridge;

class PortBridgeDialog : public QDialog
{
  Q_OBJECT

public:
  explicit PortBridgeDialog(LocalhostBridge *bridge, QWidget *parent = nullptr);
  ~PortBridgeDialog() override = default;

  void refreshUi();

private:
  void populateServerTable();
  void populateClientTable();
  void handleManualShare();

  LocalhostBridge *m_bridge = nullptr;
  QLabel *m_statusLabel = nullptr;
  QLabel *m_hintLabel = nullptr;
  QTableWidget *m_table = nullptr;
  QWidget *m_manualRow = nullptr;
  QLineEdit *m_manualPortEdit = nullptr;
  QPushButton *m_refreshButton = nullptr;
};

} // namespace deskflow::gui
