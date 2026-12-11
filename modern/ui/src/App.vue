<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'

type Direction = 'up' | 'down' | 'left' | 'right'

interface CoreConfig {
  mode: 'server' | 'client'
  computerName: string
  remoteHost: string
  peerName: string
  peerDirection: Direction
  corePort: number
}

interface CoreStatus {
  running: boolean
  config: CoreConfig
  localIPs: string[]
  downloadsPath: string
}

interface ServerPortItem {
  port: number
  pid: number
  processName: string
  shared: boolean
  manual: boolean
  activeTunnels: number
}

interface ClientPortItem {
  port: number
  processName: string
  listening: boolean
  disconnectedByUser: boolean
  errorText: string
  activeTunnels: number
}

interface BridgeSnapshot {
  role: 'server' | 'client' | ''
  bridgePort: number
  connectedClients: number
  controlConnected: boolean
  remoteServerName: string
  remoteHost: string
  downloadsShared: boolean
  remoteDownloadsOn: boolean
  syncedFilesCount: number
  lastSyncedFile: string
  sharedPorts: ServerPortItem[]
  detectedPorts: ServerPortItem[]
  clientPorts: ClientPortItem[]
}

const showSettings = ref(false)
const filterOrPort = ref('')
const toastMsg = ref('')
let toastTimer: number | undefined

const core = ref<CoreStatus>({
  running: false,
  config: {
    mode: 'server',
    computerName: '',
    remoteHost: '',
    peerName: '',
    peerDirection: 'up',
    corePort: 24800,
  },
  localIPs: [],
  downloadsPath: '~/Downloads',
})

const bridge = ref<BridgeSnapshot>({
  role: 'server',
  bridgePort: 24801,
  connectedClients: 0,
  controlConnected: false,
  remoteServerName: '',
  remoteHost: '',
  downloadsShared: false,
  remoteDownloadsOn: false,
  syncedFilesCount: 0,
  lastSyncedFile: '',
  sharedPorts: [],
  detectedPorts: [],
  clientPorts: [],
})

const draftCfg = reactive<CoreConfig>({
  mode: 'server',
  computerName: '',
  remoteHost: '',
  peerName: '',
  peerDirection: 'up',
  corePort: 24800,
})
let cfgSyncedOnce = false

function toast(msg: string) {
  toastMsg.value = msg
  if (toastTimer) window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => {
    toastMsg.value = ''
  }, 2000)
}

async function apiPost<T = any>(path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: body !== undefined ? JSON.stringify(body) : '{}',
  })
  const json = await res.json()
  if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
  return json
}

function applyState(data: { core: CoreStatus; bridge: BridgeSnapshot }) {
  core.value = data.core
  bridge.value = data.bridge
  if (!cfgSyncedOnce) {
    Object.assign(draftCfg, data.core.config)
    cfgSyncedOnce = true
  } else if (!isDraggingMonitor.value) {
    draftCfg.peerDirection = data.core.config.peerDirection
  }
}

const isServer = computed(() => core.value.config.mode === 'server')

const statusSummary = computed(() => {
  if (isServer.value) {
    const cli = bridge.value.connectedClients
    return cli > 0 ? `已连接 ${cli} 台客户端` : '等待客户端连接'
  }
  return bridge.value.controlConnected
    ? `已连接 ${bridge.value.remoteServerName || bridge.value.remoteHost}`
    : '未连接主机'
})

const downloadsOn = computed(() =>
  isServer.value ? bridge.value.downloadsShared : bridge.value.remoteDownloadsOn
)

// ==================== DRAGGABLE MULTI-DISPLAY ARRANGEMENT ====================
const canvasRef = ref<HTMLElement | null>(null)
const canvasWidth = ref(678)
const canvasHeight = 196
const monW = 108
const monH = 68
const snapGap = 4

const isDraggingMonitor = ref(false)
const dragPos = reactive({ x: 0, y: 0 })
const hoverDirection = ref<Direction>('up')
let dragOffset = { x: 0, y: 0 }

const primaryBox = computed(() => ({
  x: Math.round((canvasWidth.value - monW) / 2),
  y: Math.round((canvasHeight - monH) / 2),
}))

function snappedCoords(dir: Direction) {
  const p = primaryBox.value
  switch (dir) {
    case 'up':
      return { x: p.x, y: p.y - monH - snapGap }
    case 'down':
      return { x: p.x, y: p.y + monH + snapGap }
    case 'left':
      return { x: p.x - monW - snapGap, y: p.y }
    case 'right':
      return { x: p.x + monW + snapGap, y: p.y }
  }
}

const secondaryStyle = computed(() => {
  const pos = isDraggingMonitor.value
    ? dragPos
    : snappedCoords(core.value.config.peerDirection || 'up')
  return {
    left: `${pos.x}px`,
    top: `${pos.y}px`,
  }
})

const ghostStyle = computed(() => {
  const pos = snappedCoords(hoverDirection.value)
  return {
    left: `${pos.x}px`,
    top: `${pos.y}px`,
  }
})

function computeNearestDirection(x: number, y: number): Direction {
  const cx = x + monW / 2
  const cy = y + monH / 2
  const px = primaryBox.value.x + monW / 2
  const py = primaryBox.value.y + monH / 2
  const dx = cx - px
  const dy = cy - py
  // Normalize by aspect ratio of monitor so top/bottom & left/right feel equally responsive
  if (Math.abs(dx) / monW > Math.abs(dy) / monH) {
    return dx < 0 ? 'left' : 'right'
  }
  return dy < 0 ? 'up' : 'down'
}

function updateCanvasWidth() {
  if (canvasRef.value) {
    canvasWidth.value = canvasRef.value.clientWidth
  }
}

function onMonitorPointerDown(e: PointerEvent) {
  if (!isServer.value) return
  updateCanvasWidth()
  const cur = snappedCoords(core.value.config.peerDirection || 'up')
  dragPos.x = cur.x
  dragPos.y = cur.y
  hoverDirection.value = core.value.config.peerDirection || 'up'

  const rect = canvasRef.value?.getBoundingClientRect()
  if (!rect) return
  dragOffset = {
    x: e.clientX - rect.left - cur.x,
    y: e.clientY - rect.top - cur.y,
  }
  isDraggingMonitor.value = true
  ;(e.currentTarget as HTMLElement)?.setPointerCapture(e.pointerId)
}

function onMonitorPointerMove(e: PointerEvent) {
  if (!isDraggingMonitor.value || !canvasRef.value) return
  const rect = canvasRef.value.getBoundingClientRect()
  const nx = Math.max(8, Math.min(canvasWidth.value - monW - 8, e.clientX - rect.left - dragOffset.x))
  const ny = Math.max(6, Math.min(canvasHeight - monH - 6, e.clientY - rect.top - dragOffset.y))
  dragPos.x = nx
  dragPos.y = ny
  hoverDirection.value = computeNearestDirection(nx, ny)
}

async function onMonitorPointerUp(e: PointerEvent) {
  if (!isDraggingMonitor.value) return
  isDraggingMonitor.value = false
  try {
    ;(e.currentTarget as HTMLElement)?.releasePointerCapture(e.pointerId)
  } catch {
    // ignore
  }

  const nextDir = hoverDirection.value
  if (nextDir === core.value.config.peerDirection) return

  core.value.config.peerDirection = nextDir
  draftCfg.peerDirection = nextDir
  try {
    const state = await apiPost('/api/core/save', {
      ...core.value.config,
      peerDirection: nextDir,
    })
    applyState(state)
    const dirLabel: Record<Direction, string> = {
      up: '上方',
      down: '下方',
      left: '左侧',
      right: '右侧',
    }
    toast(`副屏位置已移至${dirLabel[nextDir]}`)
  } catch (err: any) {
    toast(err.message)
  }
}

// ==================== CORE / DOWNLOADS / PORTS ACTIONS ====================
async function toggleCore() {
  try {
    const state = await apiPost(core.value.running ? '/api/core/stop' : '/api/core/start')
    applyState(state)
  } catch (e: any) {
    toast(e.message)
  }
}

async function saveConnectionSettings() {
  try {
    const state = await apiPost('/api/core/save', draftCfg)
    Object.assign(draftCfg, state.core.config)
    applyState(state)
    showSettings.value = false
    toast('设置已保存')
  } catch (e: any) {
    toast(e.message)
  }
}

async function toggleDownloads() {
  if (!isServer.value) return
  try {
    const state = await apiPost('/api/downloads/toggle', {
      shared: !bridge.value.downloadsShared,
    })
    applyState(state)
  } catch (e: any) {
    toast(e.message)
  }
}

async function openLocalDownloads() {
  await apiPost('/api/reveal-downloads')
}

async function togglePortShare(port: number, nextShared: boolean) {
  // Instant optimistic UI transition between pinned top & bottom unshared list
  if (nextShared) {
    const idx = bridge.value.detectedPorts.findIndex((p) => p.port === port)
    if (idx >= 0) {
      const item = { ...bridge.value.detectedPorts[idx], shared: true }
      bridge.value.detectedPorts.splice(idx, 1)
      bridge.value.sharedPorts.push(item)
      bridge.value.sharedPorts.sort((a, b) => a.port - b.port)
    }
    bridge.value.downloadsShared = true
  } else {
    const idx = bridge.value.sharedPorts.findIndex((p) => p.port === port)
    if (idx >= 0) {
      const item = { ...bridge.value.sharedPorts[idx], shared: false, activeTunnels: 0 }
      bridge.value.sharedPorts.splice(idx, 1)
      if (!item.manual) {
        bridge.value.detectedPorts.push(item)
        bridge.value.detectedPorts.sort((a, b) => a.port - b.port)
      }
    }
  }

  try {
    const state = await apiPost('/api/ports/share', { port, shared: nextShared })
    applyState(state)
  } catch (e: any) {
    toast(e.message)
  }
}

async function submitFilterOrManualPort() {
  const raw = filterOrPort.value.trim()
  const p = Number(raw)
  if (Number.isInteger(p) && p > 0 && p <= 65535) {
    filterOrPort.value = ''
    await togglePortShare(p, true)
  }
}

const filteredDetected = computed(() => {
  const q = filterOrPort.value.trim().toLowerCase()
  if (!q) return bridge.value.detectedPorts
  return bridge.value.detectedPorts.filter(
    (item) => String(item.port).includes(q) || item.processName.toLowerCase().includes(q)
  )
})

const activeClientPorts = computed(() =>
  bridge.value.clientPorts.filter((p) => !p.disconnectedByUser)
)
const pausedClientPorts = computed(() =>
  bridge.value.clientPorts.filter((p) => p.disconnectedByUser)
)

async function toggleClientPort(port: number, disconnect: boolean) {
  try {
    const state = await apiPost('/api/client/disconnect', { port, disconnected: disconnect })
    applyState(state)
  } catch (e: any) {
    toast(e.message)
  }
}

async function openBrowser(port: number) {
  await apiPost('/api/open-url', { url: `http://localhost:${port}` })
}

let es: EventSource | null = null
let ro: ResizeObserver | null = null

onMounted(async () => {
  updateCanvasWidth()
  if (canvasRef.value) {
    ro = new ResizeObserver(() => updateCanvasWidth())
    ro.observe(canvasRef.value)
  }

  try {
    const res = await fetch('/api/state')
    if (res.ok) applyState(await res.json())
  } catch {
    // ignore
  }

  es = new EventSource('/api/events')
  es.onmessage = (ev) => {
    try {
      applyState(JSON.parse(ev.data))
    } catch {
      // ignore
    }
  }
})

onUnmounted(() => {
  es?.close()
  ro?.disconnect()
})
</script>

<template>
  <div class="page">
    <!-- Minimal Header -->
    <header class="header">
      <div class="header-left">
        <span class="app-name">Deskflow</span>
        <span class="status-text">
          <span class="status-dot" :class="{ on: isServer ? bridge.connectedClients > 0 : bridge.controlConnected }"></span>
          <span>{{ statusSummary }}</span>
        </span>
      </div>
      <div class="header-right">
        <button class="link-btn" @click="showSettings = !showSettings">
          {{ showSettings ? '完成' : '连接设置' }}
        </button>
      </div>
    </header>

    <!-- CARD 1: Screen Arrangement & KVM Switch -->
    <section class="card">
      <div class="card-row">
        <div>
          <div class="row-title">屏幕与键鼠共享</div>
          <div class="row-desc">
            {{ isServer ? '拖动副屏调整跨屏衔接方向' : `连接到主机 ${core.config.remoteHost || '未设置'}` }}
          </div>
        </div>
        <button
          class="switch"
          :class="{ checked: core.running }"
          @click="toggleCore"
          :title="core.running ? '点击停止键鼠共享' : '点击启动键鼠共享'"
        ></button>
      </div>

      <!-- Optional Low-key Connection Settings Fold -->
      <div class="settings-fold" v-if="showSettings">
        <div class="field-inline">
          <span>模式</span>
          <select class="input-minimal" v-model="draftCfg.mode">
            <option value="server">主机 (Server)</option>
            <option value="client">客户端 (Client)</option>
          </select>
        </div>
        <div class="field-inline">
          <span>本机名</span>
          <input class="input-minimal mono" v-model="draftCfg.computerName" style="width: 130px" />
        </div>
        <div class="field-inline" v-if="draftCfg.mode === 'server'">
          <span>客户端名</span>
          <input class="input-minimal mono" v-model="draftCfg.peerName" style="width: 145px" />
        </div>
        <div class="field-inline" v-else>
          <span>主机 IP</span>
          <input class="input-minimal mono" v-model="draftCfg.remoteHost" placeholder="192.168.x.x" style="width: 135px" />
        </div>
        <button class="ghost-btn" @click="saveConnectionSettings">保存</button>
      </div>

      <!-- Multi-Display Drag Canvas (Server arranges directly by dragging) -->
      <div class="display-canvas" ref="canvasRef" v-if="isServer">
        <div v-if="isDraggingMonitor" class="monitor-ghost" :style="ghostStyle"></div>

        <div
          class="monitor primary"
          :style="{ left: `${primaryBox.x}px`, top: `${primaryBox.y}px` }"
        >
          <div class="mon-label">{{ core.config.computerName || '主机' }}</div>
          <div class="mon-sub">主屏幕</div>
        </div>

        <div
          class="monitor secondary"
          :class="{ dragging: isDraggingMonitor }"
          :style="secondaryStyle"
          @pointerdown="onMonitorPointerDown"
          @pointermove="onMonitorPointerMove"
          @pointerup="onMonitorPointerUp"
          @pointercancel="onMonitorPointerUp"
        >
          <div class="mon-label">{{ core.config.peerName || '客户端' }}</div>
          <div class="mon-sub">拖动调整位置</div>
        </div>

        <span class="canvas-hint" v-if="core.localIPs.length">
          本机 IP: {{ core.localIPs[0] }}
        </span>
      </div>
    </section>

    <!-- CARD 2: Downloads Folder Auto-Sync -->
    <section class="card">
      <div class="card-row">
        <div>
          <div class="row-title">共享 Downloads 目录</div>
          <div class="row-desc">
            <template v-if="isServer">
              客户端下载的文件自动同步至本机 Downloads，两端可直接打开使用
              <span v-if="bridge.lastSyncedFile" class="mono"> · 最近: {{ bridge.lastSyncedFile }}</span>
            </template>
            <template v-else>
              <span v-if="downloadsOn">
                已与主机 Downloads 打通 · 本机下载的文件将自动同步至主机并可在本地直接使用
                <span v-if="bridge.lastSyncedFile" class="mono">（最近: {{ bridge.lastSyncedFile }}）</span>
              </span>
              <span v-else>主机未开启 Downloads 目录共享</span>
            </template>
          </div>
        </div>
        <div class="port-right">
          <button class="link-btn" @click="openLocalDownloads">打开目录</button>
          <button
            v-if="isServer"
            class="switch"
            :class="{ checked: bridge.downloadsShared }"
            @click="toggleDownloads"
          ></button>
          <span v-else class="status-dot" :class="{ on: downloadsOn }"></span>
        </div>
      </div>
    </section>

    <!-- CARD 3: Localhost Ports (Pinned Shared Section + Separate Unshared List) -->
    <section class="card" v-if="isServer">
      <!-- Top Group: Shared Ports (Pinned) -->
      <template v-if="bridge.sharedPorts.length > 0">
        <div class="group-header">
          <span>已共享端口 ({{ bridge.sharedPorts.length }})</span>
          <span>客户端可通过 localhost 直接访问</span>
        </div>
        <div class="port-item" v-for="item in bridge.sharedPorts" :key="item.port">
          <div class="port-info">
            <span class="port-addr mono">localhost:{{ item.port }}</span>
            <span class="port-proc mono">{{ item.processName }}</span>
          </div>
          <div class="port-right">
            <button
              class="switch checked"
              @click="togglePortShare(item.port, false)"
              title="关闭共享"
            ></button>
          </div>
        </div>
      </template>

      <!-- Bottom Separate Group: Unshared Detected Ports -->
      <div class="group-header" :class="{ 'not-first': bridge.sharedPorts.length > 0 }">
        <span>本地端口</span>
        <input
          class="input-minimal mono"
          v-model="filterOrPort"
          placeholder="搜索或输入端口回车共享"
          style="width: 175px; height: 24px"
          @keyup.enter="submitFilterOrManualPort"
        />
      </div>

      <div v-if="filteredDetected.length === 0" class="empty-row">
        暂无未共享的本地开发端口
      </div>
      <div class="port-item" v-for="item in filteredDetected" :key="item.port">
        <div class="port-info">
          <span class="port-addr mono">localhost:{{ item.port }}</span>
          <span class="port-proc mono">{{ item.processName }}</span>
        </div>
        <div class="port-right">
          <button
            class="switch"
            @click="togglePortShare(item.port, true)"
            title="开启共享"
          ></button>
        </div>
      </div>
    </section>

    <!-- CARD 3 (Client View): Auto-Connected Localhost Ports -->
    <section class="card" v-else>
      <div class="group-header">
        <span>已映射端口 ({{ activeClientPorts.length }})</span>
        <span>本机可直接通过 localhost 访问</span>
      </div>

      <div v-if="activeClientPorts.length === 0" class="empty-row">
        {{ bridge.controlConnected ? '主机暂未共享端口' : '等待连接主机...' }}
      </div>
      <div class="port-item" v-for="item in activeClientPorts" :key="item.port">
        <div class="port-info">
          <span class="port-addr mono">localhost:{{ item.port }}</span>
          <span class="port-proc mono">{{ item.processName }}</span>
          <span class="port-err" v-if="!item.listening">本机端口被占用</span>
        </div>
        <div class="port-right">
          <button class="link-btn primary" v-if="item.listening" @click="openBrowser(item.port)">
            打开
          </button>
          <button
            class="switch checked"
            @click="toggleClientPort(item.port, true)"
            title="断开此端口"
          ></button>
        </div>
      </div>

      <template v-if="pausedClientPorts.length > 0">
        <div class="group-header not-first">
          <span>已手动断开</span>
        </div>
        <div class="port-item" v-for="item in pausedClientPorts" :key="item.port">
          <div class="port-info">
            <span class="port-addr mono" style="color: var(--text-sub)">localhost:{{ item.port }}</span>
            <span class="port-proc mono">{{ item.processName }}</span>
          </div>
          <div class="port-right">
            <button
              class="switch"
              @click="toggleClientPort(item.port, false)"
              title="重新连接"
            ></button>
          </div>
        </div>
      </template>
    </section>

    <div class="toast" v-if="toastMsg">{{ toastMsg }}</div>
  </div>
</template>
