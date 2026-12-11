<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'

interface CoreConfig {
  mode: 'server' | 'client'
  computerName: string
  remoteHost: string
  peerName: string
  peerDirection: 'up' | 'down' | 'left' | 'right'
  corePort: number
}

interface CoreStatus {
  running: boolean
  managedByUs: boolean
  usingService: boolean
  coreBinary: string
  config: CoreConfig
  localIPs: string[]
  logs: string[]
  platform: string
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
  sharedPorts: ServerPortItem[]
  detectedPorts: ServerPortItem[]
  clientPorts: ClientPortItem[]
}

interface SharedFileItem {
  name: string
  size: number
  modTime: number
}

const activeTab = ref<'ports' | 'downloads'>('ports')
const theme = ref<'dark' | 'light'>('dark')
const showConfigDrawer = ref(false)
const showLogModal = ref(false)
const searchQuery = ref('')
const manualPortInput = ref('')
const toastMsg = ref('')
let toastTimer: number | undefined

const core = ref<CoreStatus>({
  running: false,
  managedByUs: false,
  usingService: false,
  coreBinary: '',
  config: {
    mode: 'server',
    computerName: '',
    remoteHost: '',
    peerName: '',
    peerDirection: 'up',
    corePort: 24800,
  },
  localIPs: [],
  logs: [],
  platform: 'darwin',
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
let cfgInitialized = false

const files = ref<SharedFileItem[]>([])
const filesLoading = ref(false)
const pullingFile = ref('')
const uploading = ref(false)
const isDragging = ref(false)
const fileInputRef = ref<HTMLInputElement | null>(null)

function showToast(msg: string) {
  toastMsg.value = msg
  if (toastTimer) window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => {
    toastMsg.value = ''
  }, 2600)
}

function toggleTheme() {
  theme.value = theme.value === 'dark' ? 'light' : 'dark'
  document.documentElement.setAttribute('data-theme', theme.value)
}

function applyFullState(data: { core: CoreStatus; bridge: BridgeSnapshot }) {
  core.value = data.core
  bridge.value = data.bridge
  if (!cfgInitialized) {
    Object.assign(draftCfg, data.core.config)
    cfgInitialized = true
  }
}

async function apiPost<T = any>(path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: body !== undefined ? JSON.stringify(body) : '{}',
  })
  const json = await res.json()
  if (!res.ok) {
    throw new Error(json.error || `HTTP ${res.status}`)
  }
  return json
}

const isServer = computed(() => core.value.config.mode === 'server')

const pinnedCount = computed(() => {
  if (isServer.value) {
    return bridge.value.sharedPorts.length
  }
  return bridge.value.clientPorts.filter((p) => p.listening && !p.disconnectedByUser).length
})

const clientConnectedPorts = computed(() =>
  bridge.value.clientPorts.filter((p) => !p.disconnectedByUser)
)
const clientDisconnectedPorts = computed(() =>
  bridge.value.clientPorts.filter((p) => p.disconnectedByUser)
)

const filteredDetectedPorts = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  if (!q) return bridge.value.detectedPorts
  return bridge.value.detectedPorts.filter(
    (item) => String(item.port).includes(q) || item.processName.toLowerCase().includes(q)
  )
})

const downloadsActive = computed(() =>
  isServer.value ? bridge.value.downloadsShared : bridge.value.remoteDownloadsOn
)

// Optimistic + instant Share toggle
async function toggleSharePort(port: number, nextShared: boolean, label = '') {
  // Optimistic local state update so UI reacts within 1 frame
  if (nextShared) {
    const idx = bridge.value.detectedPorts.findIndex((p) => p.port === port)
    if (idx >= 0) {
      const moved = { ...bridge.value.detectedPorts[idx], shared: true }
      bridge.value.detectedPorts.splice(idx, 1)
      bridge.value.sharedPorts.push(moved)
      bridge.value.sharedPorts.sort((a, b) => a.port - b.port)
    }
    bridge.value.downloadsShared = true
  } else {
    const idx = bridge.value.sharedPorts.findIndex((p) => p.port === port)
    if (idx >= 0) {
      const moved = { ...bridge.value.sharedPorts[idx], shared: false, activeTunnels: 0 }
      bridge.value.sharedPorts.splice(idx, 1)
      if (!moved.manual) {
        bridge.value.detectedPorts.push(moved)
        bridge.value.detectedPorts.sort((a, b) => a.port - b.port)
      }
    }
  }

  try {
    const state = await apiPost('/api/ports/share', { port, shared: nextShared, label })
    applyFullState(state)
    showToast(nextShared ? `已共享 localhost:${port}（Downloads 共享已就绪）` : `已取消共享 :${port}`)
  } catch (e: any) {
    showToast(`操作失败: ${e.message}`)
  }
}

async function addManualPort() {
  const p = Number(manualPortInput.value.trim())
  if (!Number.isInteger(p) || p <= 0 || p > 65535) {
    showToast('请输入 1 ~ 65535 之间的有效端口号')
    return
  }
  manualPortInput.value = ''
  await toggleSharePort(p, true, 'custom')
}

async function refreshPorts() {
  try {
    const state = await apiPost('/api/ports/refresh')
    applyFullState(state)
    showToast('已刷新本地监听端口')
  } catch (e: any) {
    showToast(e.message)
  }
}

async function toggleClientPort(port: number, disconnect: boolean) {
  try {
    const state = await apiPost('/api/client/disconnect', { port, disconnected: disconnect })
    applyFullState(state)
    showToast(disconnect ? `已断开本机 localhost:${port}` : `已重新连接 localhost:${port}`)
  } catch (e: any) {
    showToast(e.message)
  }
}

async function toggleDownloadsShare(nextVal: boolean) {
  try {
    const state = await apiPost('/api/downloads/toggle', { shared: nextVal })
    applyFullState(state)
    showToast(nextVal ? '已开启 Downloads 目录共享' : '已关闭 Downloads 目录共享')
    if (activeTab.value === 'downloads') {
      await loadDownloadsFiles()
    }
  } catch (e: any) {
    showToast(e.message)
  }
}

async function saveCoreConfig() {
  try {
    const state = await apiPost('/api/core/save', draftCfg)
    Object.assign(draftCfg, state.core.config)
    applyFullState(state)
    showConfigDrawer.value = false
    showToast('配置已保存并生效')
  } catch (e: any) {
    showToast(`保存失败: ${e.message}`)
  }
}

async function toggleCoreProcess() {
  try {
    const endpoint = core.value.running ? '/api/core/stop' : '/api/core/start'
    const state = await apiPost(endpoint)
    applyFullState(state)
    showToast(state.core.running ? '键鼠共享内核已启动' : '键鼠共享内核已停止')
  } catch (e: any) {
    showToast(`操作失败: ${e.message}`)
  }
}

async function openUrl(url: string) {
  await apiPost('/api/open-url', { url })
}

async function copyText(text: string) {
  try {
    await navigator.clipboard.writeText(text)
    showToast(`已复制 ${text}`)
  } catch {
    showToast(text)
  }
}

async function revealLocalDownloads(fileName = '') {
  const q = fileName ? `?name=${encodeURIComponent(fileName)}` : ''
  await apiPost(`/api/reveal-downloads${q}`)
}

async function loadDownloadsFiles() {
  filesLoading.value = true
  try {
    const res = await fetch('/api/downloads/list')
    const data = await res.json()
    if (res.ok) {
      files.value = data.files || []
    } else {
      showToast(data.error || '加载文件列表失败')
    }
  } catch (e: any) {
    showToast(e.message)
  } finally {
    filesLoading.value = false
  }
}

async function pullFileToLocal(name: string, revealAfter = false) {
  pullingFile.value = name
  try {
    const res = await apiPost<{ savedPath: string; fileName: string }>('/api/downloads/pull', {
      name,
      reveal: revealAfter,
    })
    showToast(`已保存到本机 Downloads: ${res.fileName}`)
  } catch (e: any) {
    showToast(e.message)
  } finally {
    pullingFile.value = ''
  }
}

async function uploadFiles(fileList: FileList | null) {
  if (!fileList || fileList.length === 0) return
  uploading.value = true
  try {
    for (let i = 0; i < fileList.length; i++) {
      const f = fileList[i]
      const res = await fetch(`/api/downloads/upload?name=${encodeURIComponent(f.name)}`, {
        method: 'POST',
        body: f,
      })
      const data = await res.json()
      if (!res.ok) {
        throw new Error(data.error || '上传失败')
      }
      showToast(`已发送至共享 Downloads: ${data.savedAs}`)
    }
    await loadDownloadsFiles()
  } catch (e: any) {
    showToast(e.message)
  } finally {
    uploading.value = false
    if (fileInputRef.value) fileInputRef.value.value = ''
  }
}

function onDropFiles(e: DragEvent) {
  isDragging.value = false
  if (e.dataTransfer?.files?.length) {
    uploadFiles(e.dataTransfer.files)
  }
}

function switchToDownloadsTab() {
  activeTab.value = 'downloads'
  loadDownloadsFiles()
}

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`
}

function formatTime(ms: number): string {
  const d = new Date(ms)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

let es: EventSource | null = null

onMounted(async () => {
  document.documentElement.setAttribute('data-theme', theme.value)
  try {
    const res = await fetch('/api/state')
    if (res.ok) {
      applyFullState(await res.json())
    }
  } catch {
    // ignore initial fetch error
  }

  es = new EventSource('/api/events')
  es.onmessage = (ev) => {
    try {
      applyFullState(JSON.parse(ev.data))
    } catch {
      // ignore malformed frame
    }
  }
})

onUnmounted(() => {
  es?.close()
})
</script>

<template>
  <div class="shell">
    <!-- Top Header -->
    <header class="topbar">
      <div class="brand-group">
        <div class="brand-logo">D</div>
        <span class="brand-title">Deskflow Studio</span>

        <span class="role-pill">
          <span class="dot" :class="core.running ? 'online' : 'warn'"></span>
          <span>{{ isServer ? 'Server · 主控端' : 'Client · 受控端' }}</span>
          <span class="mono" style="opacity: 0.75">{{ core.config.computerName }}</span>
        </span>

        <span class="role-pill" v-if="isServer">
          <span class="dot" :class="bridge.connectedClients > 0 ? 'online' : ''"></span>
          <span class="tabular">桥接客户端: {{ bridge.connectedClients }}</span>
        </span>
        <span class="role-pill" v-else>
          <span class="dot" :class="bridge.controlConnected ? 'online' : 'warn'"></span>
          <span>{{ bridge.controlConnected ? `已连 ${bridge.remoteServerName || bridge.remoteHost}` : '等待连接主控端...' }}</span>
        </span>
      </div>

      <!-- Center Segmented Tabs -->
      <div class="segmented">
        <button
          class="seg-btn"
          :class="{ active: activeTab === 'ports' }"
          @click="activeTab = 'ports'"
        >
          <span>端口桥接</span>
          <span class="badge" :class="{ emerald: pinnedCount > 0 }">{{ pinnedCount }}</span>
        </button>
        <button
          class="seg-btn"
          :class="{ active: activeTab === 'downloads' }"
          @click="switchToDownloadsTab"
        >
          <span class="dot" :class="downloadsActive ? 'online' : ''"></span>
          <span>共享 Downloads</span>
        </button>
      </div>

      <!-- Right Controls -->
      <div class="topbar-actions">
        <button
          class="btn"
          :class="core.running ? 'btn-danger-soft' : 'btn-emerald'"
          @click="toggleCoreProcess"
        >
          {{ core.running ? '停止键鼠' : '启动键鼠' }}
        </button>
        <button class="btn" @click="showConfigDrawer = !showConfigDrawer">
          {{ showConfigDrawer ? '收起配置' : '拓扑设置' }}
        </button>
        <button class="btn" @click="showLogModal = true">日志</button>
        <button class="btn btn-sm" @click="toggleTheme" :title="theme === 'dark' ? '切换亮色' : '切换暗色'">
          {{ theme === 'dark' ? '☀' : '☾' }}
        </button>
      </div>
    </header>

    <!-- Collapsible KVM Topology & Role Config Bar -->
    <div class="config-drawer" v-if="showConfigDrawer">
      <div class="field">
        <label>角色</label>
        <select class="select" v-model="draftCfg.mode">
          <option value="server">Server（提供键鼠与本地端口）</option>
          <option value="client">Client（接收键鼠并映射 localhost）</option>
        </select>
      </div>

      <div class="field">
        <label>本机名称</label>
        <input class="input mono" v-model="draftCfg.computerName" style="width: 150px" />
      </div>

      <template v-if="draftCfg.mode === 'server'">
        <div class="field">
          <label>受控端名称</label>
          <input class="input mono" v-model="draftCfg.peerName" placeholder="如 DESKTOP-NOS3UIK" style="width: 165px" />
        </div>
        <div class="field">
          <label>受控端位于本机</label>
          <select class="select" v-model="draftCfg.peerDirection">
            <option value="up">上方 (Up)</option>
            <option value="down">下方 (Down)</option>
            <option value="left">左侧 (Left)</option>
            <option value="right">右侧 (Right)</option>
          </select>
        </div>
        <div class="field" v-if="core.localIPs.length">
          <label>本机 IP:</label>
          <span class="mono" style="color: var(--emerald)">{{ core.localIPs.join(', ') }}</span>
        </div>
      </template>

      <template v-else>
        <div class="field">
          <label>主控端 IP</label>
          <input class="input mono" v-model="draftCfg.remoteHost" placeholder="如 192.168.211.33" style="width: 165px" />
        </div>
      </template>

      <button class="btn btn-primary" @click="saveCoreConfig">保存并应用</button>
    </div>

    <!-- ==================== TAB 1: PORTS BRIDGE ==================== -->
    <main class="main-scroll" v-if="activeTab === 'ports'">
      <!-- SECTION 1 (PINNED TOP): SHARED / ACTIVE PORTS + DOWNLOADS SHARE -->
      <section class="section-card pinned">
        <div class="section-header">
          <div class="section-title-wrap">
            <span class="dot" :class="pinnedCount > 0 || downloadsActive ? 'online' : ''"></span>
            <span class="section-title">
              {{ isServer ? '已共享专区（置顶）' : '已映射至本机 Localhost（置顶）' }}
            </span>
            <span class="badge emerald">{{ pinnedCount }}</span>
          </div>
          <span class="section-sub">
            {{ isServer ? '仅此区域内的项目对客户端开放，随时可取消' : '服务端共享的端口已自动映射至本机 127.0.0.1' }}
          </span>
        </div>

        <!-- Pinned Downloads Folder Share Card -->
        <div class="downloads-banner">
          <div class="dl-banner-left">
            <div class="dl-icon" :class="{ active: downloadsActive }">⬇</div>
            <div class="dl-meta">
              <div class="dl-title">
                <span>Downloads 目录共享</span>
                <span class="status-tag ok" v-if="downloadsActive">已共享互通</span>
                <span class="status-tag muted" v-else>未开启</span>
              </div>
              <div class="dl-desc mono">
                {{ isServer ? `${core.downloadsPath}（点击端口 Share 后自动开启）` : (downloadsActive ? '主控端已开放 Downloads 目录，可直接拉取或投递文件' : '等待主控端开启 Share...') }}
              </div>
            </div>
          </div>

          <div class="row-actions">
            <button class="btn btn-sm" @click="revealLocalDownloads()">打开本机目录</button>
            <button class="btn btn-sm btn-primary" v-if="downloadsActive" @click="switchToDownloadsTab">
              浏览共享文件
            </button>
            <button
              v-if="isServer"
              class="btn btn-sm"
              :class="bridge.downloadsShared ? 'btn-danger-soft' : 'btn-emerald'"
              @click="toggleDownloadsShare(!bridge.downloadsShared)"
            >
              {{ bridge.downloadsShared ? '关闭目录共享' : '开启目录共享' }}
            </button>
          </div>
        </div>

        <!-- SERVER: Pinned Shared Ports List -->
        <div class="rows-list" v-if="isServer">
          <div v-if="bridge.sharedPorts.length === 0" class="empty-box">
            暂无已共享端口 —— 在下方「本地监听端口」列表中点击 <b>Share</b> 后将置顶在此处展示
          </div>

          <div class="port-row" v-for="item in bridge.sharedPorts" :key="item.port">
            <div class="port-left">
              <span class="dot online"></span>
              <span class="port-number mono">http://localhost:{{ item.port }}</span>
              <span class="proc-tag mono">{{ item.processName }}</span>
              <span class="status-tag ok tabular">
                共享中 · 活跃连接 {{ item.activeTunnels }}
              </span>
            </div>
            <div class="row-actions">
              <button class="btn btn-sm" @click="copyText(`http://localhost:${item.port}`)">复制链接</button>
              <button class="btn btn-sm" @click="openUrl(`http://localhost:${item.port}`)">本机打开</button>
              <button class="btn btn-sm btn-danger-soft" @click="toggleSharePort(item.port, false)">
                取消共享 (Unshare)
              </button>
            </div>
          </div>
        </div>

        <!-- CLIENT: Pinned Auto-Connected Ports List -->
        <div class="rows-list" v-else>
          <div v-if="clientConnectedPorts.length === 0" class="empty-box">
            {{ bridge.controlConnected ? '主控端暂未点击 Share 共享任何端口' : '尚未连接到主控端桥接服务（请确认主控端 IP 与运行状态）' }}
          </div>

          <div class="port-row" v-for="item in clientConnectedPorts" :key="item.port">
            <div class="port-left">
              <span class="dot" :class="item.listening ? 'online' : 'warn'"></span>
              <span class="port-number mono">http://localhost:{{ item.port }}</span>
              <span class="proc-tag mono">远端: {{ item.processName }}</span>
              <span class="status-tag ok tabular" v-if="item.listening">
                已连接 · 活跃连接 {{ item.activeTunnels }}
              </span>
              <span class="status-tag err" v-else>
                端口被本机占用 {{ item.errorText ? `(${item.errorText})` : '' }}
              </span>
            </div>
            <div class="row-actions">
              <button class="btn btn-sm btn-primary" v-if="item.listening" @click="openUrl(`http://localhost:${item.port}`)">
                浏览器打开
              </button>
              <button class="btn btn-sm" @click="copyText(`http://localhost:${item.port}`)">复制</button>
              <button class="btn btn-sm btn-danger-soft" @click="toggleClientPort(item.port, true)">
                主动断开
              </button>
            </div>
          </div>
        </div>
      </section>

      <!-- SECTION 2 (SEPARATE): SERVER DETECTED UNSHARED PORTS -->
      <section class="section-card" v-if="isServer">
        <div class="section-header">
          <div class="section-title-wrap">
            <span class="section-title">检测到的本地监听端口（未共享）</span>
            <span class="badge">{{ filteredDetectedPorts.length }}</span>
          </div>

          <div class="row-actions">
            <input
              class="input"
              v-model="searchQuery"
              placeholder="搜索端口或进程 (如 3091 / node)..."
              style="width: 210px; height: 28px"
            />
            <input
              class="input mono"
              v-model="manualPortInput"
              placeholder="自定义端口"
              style="width: 96px; height: 28px"
              @keyup.enter="addManualPort"
            />
            <button class="btn btn-sm" @click="addManualPort">+ 直接共享</button>
            <button class="btn btn-sm" @click="refreshPorts">刷新</button>
          </div>
        </div>

        <div class="rows-list">
          <div v-if="filteredDetectedPorts.length === 0" class="empty-box">
            没有更多未共享的本地端口
          </div>

          <div class="port-row" v-for="item in filteredDetectedPorts" :key="item.port">
            <div class="port-left">
              <span class="dot"></span>
              <span class="port-number mono">localhost:{{ item.port }}</span>
              <span class="proc-tag mono">{{ item.processName }}</span>
              <span class="status-tag muted tabular" v-if="item.pid">PID {{ item.pid }}</span>
            </div>
            <div class="row-actions">
              <button class="btn btn-sm btn-emerald" @click="toggleSharePort(item.port, true)">
                Share 共享
              </button>
            </div>
          </div>
        </div>
      </section>

      <!-- SECTION 2 (CLIENT): MANUALLY DISCONNECTED PORTS -->
      <section class="section-card" v-if="!isServer && clientDisconnectedPorts.length > 0">
        <div class="section-header">
          <div class="section-title-wrap">
            <span class="section-title">已在本机手动断开的端口</span>
            <span class="badge">{{ clientDisconnectedPorts.length }}</span>
          </div>
          <span class="section-sub">本机端口已释放，随时可重新映射</span>
        </div>

        <div class="rows-list">
          <div class="port-row" v-for="item in clientDisconnectedPorts" :key="item.port">
            <div class="port-left">
              <span class="dot"></span>
              <span class="port-number mono">localhost:{{ item.port }}</span>
              <span class="proc-tag mono">远端: {{ item.processName }}</span>
              <span class="status-tag muted">已由客户端主动断开</span>
            </div>
            <div class="row-actions">
              <button class="btn btn-sm btn-emerald" @click="toggleClientPort(item.port, false)">
                重新连接 (Connect)
              </button>
            </div>
          </div>
        </div>
      </section>
    </main>

    <!-- ==================== TAB 2: SHARED DOWNLOADS ==================== -->
    <main class="main-scroll" v-else>
      <section class="section-card">
        <div class="section-header">
          <div class="section-title-wrap">
            <span class="dot" :class="downloadsActive ? 'online' : ''"></span>
            <span class="section-title">
              {{ isServer ? '本机共享的 Downloads 目录' : `远端共享 Downloads (${bridge.remoteServerName || bridge.remoteHost})` }}
            </span>
            <span class="badge emerald">{{ files.length }}</span>
          </div>

          <div class="row-actions">
            <button class="btn btn-sm" @click="revealLocalDownloads()">打开本机 Downloads</button>
            <button class="btn btn-sm" @click="loadDownloadsFiles" :disabled="filesLoading">刷新列表</button>
            <button
              v-if="isServer"
              class="btn btn-sm"
              :class="bridge.downloadsShared ? 'btn-danger-soft' : 'btn-emerald'"
              @click="toggleDownloadsShare(!bridge.downloadsShared)"
            >
              {{ bridge.downloadsShared ? '停止共享' : '开启共享' }}
            </button>
          </div>
        </div>

        <!-- Drag & Drop / Upload Bar -->
        <div
          v-if="downloadsActive"
          class="dropzone"
          :class="{ dragging: isDragging }"
          @dragover.prevent="isDragging = true"
          @dragleave.prevent="isDragging = false"
          @drop.prevent="onDropFiles"
        >
          <div>
            <div style="font-weight: 600; margin-bottom: 2px">
              {{ isServer ? '投递文件至共享 Downloads 目录' : '发送文件到主控端 Mac 的 Downloads 目录' }}
            </div>
            <div style="font-size: 12px; color: var(--text-secondary)">
              将任意文件拖拽到此区域，或点击右侧按钮选择文件直接高速传输
            </div>
          </div>
          <div>
            <input
              ref="fileInputRef"
              type="file"
              multiple
              style="display: none"
              @change="uploadFiles(($event.target as HTMLInputElement).files)"
            />
            <button class="btn btn-primary" :disabled="uploading" @click="fileInputRef?.click()">
              {{ uploading ? '传输中...' : '选择文件发送' }}
            </button>
          </div>
        </div>

        <div v-if="!downloadsActive" class="empty-box">
          {{ isServer ? '尚未开启 Downloads 共享（点击上方「开启共享」或在端口列表中点击任意 Share 自动激活）' : '主控端尚未开启 Downloads 目录共享' }}
        </div>

        <div class="rows-list" v-else>
          <div v-if="files.length === 0 && !filesLoading" class="empty-box">
            Downloads 目录中暂无普通文件
          </div>

          <div class="port-row" v-for="f in files" :key="f.name">
            <div class="port-left" style="flex: 1">
              <span class="proc-tag mono" style="min-width: 76px; justify-content: flex-end">
                {{ formatBytes(f.size) }}
              </span>
              <span class="mono" style="font-weight: 500; word-break: break-all">{{ f.name }}</span>
            </div>

            <div class="row-actions">
              <span class="mono" style="font-size: 11.5px; color: var(--text-muted); margin-right: 8px">
                {{ formatTime(f.modTime) }}
              </span>
              <template v-if="!isServer">
                <button
                  class="btn btn-sm btn-primary"
                  :disabled="pullingFile === f.name"
                  @click="pullFileToLocal(f.name, false)"
                >
                  {{ pullingFile === f.name ? '拉取中...' : '存入本机 Downloads' }}
                </button>
                <button
                  class="btn btn-sm"
                  :disabled="pullingFile === f.name"
                  @click="pullFileToLocal(f.name, true)"
                >
                  拉取并打开位置
                </button>
              </template>
              <template v-else>
                <button class="btn btn-sm" @click="revealLocalDownloads(f.name)">在 Finder 中显示</button>
              </template>
            </div>
          </div>
        </div>
      </section>
    </main>

    <!-- Core Logs Modal -->
    <div class="modal-backdrop" v-if="showLogModal" @click.self="showLogModal = false">
      <div class="modal-panel">
        <div class="section-header">
          <span class="section-title">deskflow-core 运行日志</span>
          <button class="btn btn-sm" @click="showLogModal = false">关闭</button>
        </div>
        <pre class="log-pre">{{ core.logs.length ? core.logs.join('\n') : '暂无新日志输出（底层键鼠进程已在运行中）' }}</pre>
      </div>
    </div>

    <!-- Floating Toast -->
    <div class="toast" v-if="toastMsg">{{ toastMsg }}</div>
  </div>
</template>
