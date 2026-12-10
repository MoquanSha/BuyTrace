import { api, isMobileWebMode, isWailsAvailable, setPreviewNotifier } from './api.js';
import { renderQrSvg } from './qr.js';
import { renderStatsStrip } from './stats.js';
import {
  PLATFORMS,
  debounce,
  escapeHtml,
  formatAmount,
  formatBytes,
  formatOrderDate,
  formatRelativeTime,
  formatShortOrderDate,
  getCachedImageUrl,
  getPlatformMeta,
  highlightText
} from './utils.js';

const PAGE_SIZE = 50;

const GRID_COLS_KEY = 'buytrace_grid_cols';

function loadSavedGridCols() {
  try {
    const raw = Number(window.localStorage?.getItem(GRID_COLS_KEY));
    if (raw === 1 || raw === 2 || raw === 3) return raw;
  } catch {}
  return 1;
}

const TIME_PRESETS = [
  { id: 'all', label: '全部时间' },
  { id: '7d', label: '近7天' },
  { id: '30d', label: '近30天' },
  { id: '90d', label: '近3个月' },
  { id: 'year', label: '今年' },
  { id: 'custom', label: '自定义' }
];

const SORT_OPTIONS = [
  { id: 'time_desc', label: '按时间最新', short: '最新' },
  { id: 'amount_desc', label: '金额从高到低', short: '金额↓' },
  { id: 'amount_asc', label: '金额从低到高', short: '金额↑' }
];

const STATUS_TABS = [
  { id: 'inbox', label: '待收包裹', dot: '#2563EB' },
  { id: 'received', label: '已归档', dot: '#16A34A' },
  { id: 'active', label: '全部有效', dot: '#111827' },
  { id: 'closed', label: '已退/取消', dot: '#9CA3AF', secondary: true }
];

const INBOX_SUB_OPTIONS = [
  { id: '', label: '全部待收' },
  { id: 'arrived', label: '📦 已到站·待取' },
  { id: 'in_transit', label: '在路上' },
  { id: 'pending', label: '待发货·待付' }
];

const ALIAS_PRESETS = ['家里', '公司', '学校', '父母家'];

const state = {
  query: '',
  platform: '',
  statusCategory: 'inbox',
  inboxSubFilter: '', // '' | 'shipping' | 'pending' (used when statusCategory === 'inbox')
  addressFp: '',
  timePreset: 'all',
  startDate: '',
  endDate: '',
  sortBy: 'time_desc',
  gridCols: loadSavedGridCols(),
  activePopover: null, // 'sync' | 'tools' | 'filter' | null
  editingAddressFp: null,
  hoveredCardId: null,
  expandedGifts: new Set(),
  chartScaleMode: 'auto', // 'auto' | 'balanced' | 'linear'
  chartMonthlySeries: [],
  chartMonthlySeriesKey: '',
  items: [],
  total: 0,
  relaxedTotal: 0,
  queryMs: 0,
  loading: false,
  loadingMore: false,
  mobileError: null,
  stats: {
    totalOrders: 0,
    totalItems: 0,
    totalAmount: 0,
    effectiveAmount: 0,
    closedAmount: 0,
    hasDemoData: false,
    platforms: [],
    monthly: [],
    statusCounts: { received: 0, shipping: 0, pending: 0, closed: 0 },
    addresses: []
  },
  filteredStats: null,
  addresses: [],
  statsExpanded: false,
  accounts: [],
  syncIncremental: true,
  syncProgressMap: new Map(),
  isSyncing: false,
  systemInfo: null,
  mobileModalOpen: false,
  mobileServerInfo: { running: false, url: '', token: '' }
};

let searchSeq = 0;
let toastIdSeq = 0;
let localSyncInFlight = false;
let syncDoneErrorNotified = false;

function formatLocalDate(d) {
  const y = d.getFullYear();
  const m = String(d.getMonth() + 1).padStart(2, '0');
  const day = String(d.getDate()).padStart(2, '0');
  return `${y}-${m}-${day}`;
}

function getSelectedChartMonth(startDate, endDate) {
  const sMatch = String(startDate || '').match(/^(\d{4})-(\d{2})-01$/);
  if (!sMatch) return '';
  const year = Number(sMatch[1]);
  const month = Number(sMatch[2]);
  if (!year || month < 1 || month > 12) return '';
  const lastDay = String(new Date(year, month, 0).getDate()).padStart(2, '0');
  return endDate === `${sMatch[1]}-${sMatch[2]}-${lastDay}` ? `${sMatch[1]}-${sMatch[2]}` : '';
}

function isSmartGlobalSearchActive() {
  return Boolean(state.query.trim()) && state.statusCategory === 'inbox' && !state.inboxSubFilter;
}

function getEffectiveStatusCategory() {
  if (isSmartGlobalSearchActive()) return 'active';
  if (state.statusCategory === 'inbox' && state.inboxSubFilter) return state.inboxSubFilter;
  return state.statusCategory;
}

function getChartContextKey() {
  return [state.query.trim(), state.platform, getEffectiveStatusCategory(), state.addressFp].join('|');
}

function getActiveFacetCount() {
  let n = 0;
  if (state.statusCategory === 'inbox' && state.inboxSubFilter) n++;
  if (state.timePreset !== 'all' || state.startDate || state.endDate) n++;
  if (state.addressFp) n++;
  if (state.platform) n++;
  if (state.sortBy !== 'time_desc') n++;
  return n;
}

function hasAnyActiveFacetOrQuery() {
  return Boolean(
    state.query.trim() ||
    state.platform ||
    state.addressFp ||
    state.startDate ||
    state.endDate ||
    (state.statusCategory === 'inbox' && state.inboxSubFilter) ||
    state.statusCategory === ''
  );
}

function getDateRangeForPreset(presetId, now = new Date()) {
  if (presetId === 'all') {
    return { startDate: '', endDate: '' };
  }
  if (presetId === '7d') {
    const start = new Date(now);
    start.setDate(now.getDate() - 6);
    return { startDate: formatLocalDate(start), endDate: formatLocalDate(now) };
  }
  if (presetId === '30d') {
    const start = new Date(now);
    start.setDate(now.getDate() - 29);
    return { startDate: formatLocalDate(start), endDate: formatLocalDate(now) };
  }
  if (presetId === '90d') {
    const start = new Date(now);
    start.setDate(now.getDate() - 89);
    return { startDate: formatLocalDate(start), endDate: formatLocalDate(now) };
  }
  if (presetId === 'year') {
    return { startDate: `${now.getFullYear()}-01-01`, endDate: formatLocalDate(now) };
  }
  return { startDate: state.startDate, endDate: state.endDate };
}

function getMaxPagesForPlatform(platform, incremental) {
  if (platform === 'pdd') return incremental ? 15 : 120;
  if (platform === 'taobao') return incremental ? 8 : 35;
  if (platform === 'jd') return incremental ? 6 : 35;
  return incremental ? 8 : 35;
}

function getAddressGroupKey(g) {
  return g?.groupKey || g?.fp || '';
}

function findAddressGroupByKey(key, ...lists) {
  if (!key) return null;
  for (const list of lists) {
    if (!Array.isArray(list)) continue;
    const exact = list.find((a) => getAddressGroupKey(a) === key || a.fp === key);
    if (exact) return exact;
    const member = list.find((a) => Array.isArray(a.fps) && a.fps.includes(key));
    if (member) return member;
  }
  return null;
}

function resolveAddressFilterKey(rawFp) {
  if (!rawFp) return '';
  const match = findAddressGroupByKey(rawFp, state.filteredStats?.addresses, state.addresses);
  return match ? getAddressGroupKey(match) : rawFp;
}

function collectExistingAliases(...lists) {
  const aliases = [];
  const seen = new Set();
  for (const list of lists) {
    if (!Array.isArray(list)) continue;
    for (const g of list) {
      const a = (g?.alias || '').trim();
      if (a && !seen.has(a)) {
        seen.add(a);
        aliases.push(a);
      }
    }
  }
  return aliases;
}

function applyTimePreset(presetId) {
  state.timePreset = presetId;
  if (presetId === 'custom') {
    renderFacetPills();
    return;
  }

  const { startDate, endDate } = getDateRangeForPreset(presetId);
  state.startDate = startDate;
  state.endDate = endDate;

  renderFacetPills();
  renderSearchMeta();
  fetchOrders({ append: false });
}

// ---------- Toast ----------
function showToast(message, type = 'info', durationMs = 2800, actionOpt = null) {
  const container = document.getElementById('toast-container');
  if (!container) return;

  const id = `toast-${++toastIdSeq}`;
  const el = document.createElement('div');
  el.id = id;
  el.className = `toast ${type}`;

  const msgSpan = document.createElement('span');
  msgSpan.textContent = message;
  el.appendChild(msgSpan);

  if (actionOpt && typeof actionOpt.onClick === 'function') {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'toast-action-btn';
    btn.textContent = actionOpt.label || '撤销';
    btn.addEventListener('click', () => {
      el.remove();
      actionOpt.onClick();
    });
    el.appendChild(btn);
  }

  container.appendChild(el);

  setTimeout(() => {
    const target = document.getElementById(id);
    if (target) target.remove();
  }, durationMs);
}

setPreviewNotifier(showToast);

// ---------- Shell Mount ----------
function mountShell() {
  const app = document.getElementById('app');
  const isMac = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/i.test(navigator.platform || '');
  const shortcutLabel = isMac ? '⌘K' : 'Ctrl+K';

  app.innerHTML = `
    <div class="app-shell">
      <header class="top-header" id="top-header">
        <div class="header-inner">
          <div class="command-row">
            <div class="brand-compact" title="BuyTrace · 秒搜我在哪买的">
              <div class="brand-logo" aria-hidden="true">
                <svg width="15" height="15" viewBox="0 0 20 20" fill="none">
                  <circle cx="8.5" cy="8.5" r="5.2" stroke="currentColor" stroke-width="2"/>
                  <path d="M12.5 12.5L16.5 16.5" stroke="currentColor" stroke-width="2" stroke-linecap="round"/>
                </svg>
              </div>
              <span class="brand-name">BuyTrace</span>
            </div>

            <div class="search-input-wrap">
              <span class="search-icon" aria-hidden="true">
                <svg width="16" height="16" viewBox="0 0 20 20" fill="none">
                  <circle cx="9" cy="9" r="6" stroke="currentColor" stroke-width="1.8"/>
                  <path d="M13.5 13.5L17 17" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/>
                </svg>
              </span>
              <input
                id="search-input"
                class="search-input"
                type="text"
                placeholder="搜索商品、订单、店铺，例如：充电线、猫粮…"
                autocomplete="off"
                spellcheck="false"
              />
              <div class="search-right-meta">
                <button type="button" id="clear-search-btn" class="btn-clear-search" title="清空搜索" hidden>×</button>
                <span class="kbd-chip">${shortcutLabel}</span>
              </div>
            </div>

            <div class="header-actions" id="header-actions-slot"></div>
          </div>

          <div class="triage-row">
            <div class="status-tabs-slot" id="status-tabs-slot"></div>
            <div class="facet-pills-slot" id="facet-pills-slot"></div>
          </div>
          <div class="active-chips-slot" id="active-chips-slot" hidden></div>
        </div>
      </header>

      <main class="main-content" id="main-content">
        <div class="main-inner" id="main-inner" data-cols="${state.gridCols}">
          <div id="sync-banner-slot"></div>
          <div id="stats-slot"></div>
          <div id="orders-slot"></div>
        </div>
      </main>
    </div>
    <div class="toast-container" id="toast-container" aria-live="polite"></div>
    <div class="modal-backdrop" id="mobile-modal" hidden></div>
  `;
}

// ---------- Header Actions & Popovers ----------
function renderHeaderActions() {
  const slot = document.getElementById('header-actions-slot');
  if (!slot) return;

  if (isMobileWebMode()) {
    slot.innerHTML = `<span class="mobile-readonly-badge">局域网只读</span>`;
    return;
  }

  const { accounts, isSyncing, activePopover, syncIncremental, stats, systemInfo, queryMs } = state;
  const accountMap = new Map((accounts || []).map((a) => [a.platform, a]));

  let hasWarn = false;
  let hasError = false;
  const dotsHtml = PLATFORMS.map((p) => {
    const acc = accountMap.get(p.id);
    let cls = 'idle';
    if (acc?.lastStatus === 'error') {
      cls = 'error';
      hasError = true;
    } else if (p.id === 'pdd' && (acc?.lastStatus === 'empty_account' || (acc?.hasProfile && (acc?.orderCount || 0) === 0))) {
      cls = 'warn';
      hasWarn = true;
    } else if (acc?.hasProfile) {
      cls = 'connected';
    }
    return `<span class="hub-dot ${cls}" title="${p.short}"></span>`;
  }).join('');

  const syncLabel = isSyncing ? '同步中' : hasError ? '同步 !' : hasWarn ? '同步 !' : '同步 ✓';
  const syncOpen = activePopover === 'sync';
  const toolsOpen = activePopover === 'tools';

  // Sync & Account Hub Popover
  let syncPopoverHtml = '';
  if (syncOpen) {
    const rowsHtml = PLATFORMS.map((p) => {
      const acc = accountMap.get(p.id) || {
        platform: p.id,
        hasProfile: false,
        lastSyncAt: '',
        lastStatus: '',
        lastMessage: '',
        orderCount: 0
      };
      const isErr = acc.lastStatus === 'error';
      const isPddEmpty = p.id === 'pdd' && (acc.lastStatus === 'empty_account' || (acc.hasProfile && (acc.orderCount || 0) === 0));
      const dotClass = isErr ? 'error' : isPddEmpty ? 'warn' : acc.hasProfile ? 'connected' : '';
      const syncLabelText = acc.lastSyncAt ? formatRelativeTime(acc.lastSyncAt) : acc.hasProfile ? '待同步' : '未登录';
      const countText = acc.orderCount > 0 ? `${acc.orderCount} 笔` : '';

      return `
        <div class="hub-account-row">
          <div class="hub-account-info">
            <span class="status-dot ${dotClass}"></span>
            <span class="platform-badge ${p.id}">${p.short}</span>
            <span class="hub-account-meta">${escapeHtml(syncLabelText)}${countText ? ` · ${countText}` : ''}</span>
          </div>
          <div class="hub-account-btns">
            <button type="button" class="btn-mini" data-action="login" data-platform="${p.id}" ${isSyncing ? 'disabled' : ''}>扫码/换号</button>
            <button type="button" class="btn-mini" data-action="sync-one" data-platform="${p.id}" ${isSyncing ? 'disabled' : ''}>同步</button>
          </div>
          ${
            isPddEmpty
              ? `<div class="hub-amber-warn">拼多多当前账号暂无订单，若常用微信/另一手机号下单，请点「扫码/换号」切换。</div>`
              : ''
          }
          ${
            isErr && acc.lastMessage
              ? `
                <div class="hub-err-warn">
                  <div class="hub-err-text">${escapeHtml(acc.lastMessage)}</div>
                  <div class="hub-err-actions">
                    <button type="button" class="btn-mini primary" data-action="auth-recover" data-platform="${p.id}" ${isSyncing ? 'disabled' : ''}>打开验证窗口</button>
                  </div>
                </div>
              `
              : ''
          }
        </div>
      `;
    }).join('');

    syncPopoverHtml = `
      <div class="popover-panel sync-popover" role="dialog" aria-label="账号与同步中心">
        <div class="popover-header">
          <span class="popover-title">账号与同步</span>
          <div class="mode-toggle" role="group" aria-label="同步模式">
            <button type="button" class="mode-btn ${syncIncremental ? 'active' : ''}" data-action="set-sync-mode" data-mode="incremental" title="仅拉取最近新增订单">增量</button>
            <button type="button" class="mode-btn ${!syncIncremental ? 'active' : ''}" data-action="set-sync-mode" data-mode="deep" title="全量翻页抓取历史订单">深度</button>
          </div>
        </div>
        <div class="hub-account-list">${rowsHtml}</div>
        <div class="popover-footer">
          <button type="button" class="btn-primary" data-action="sync-all" ${isSyncing ? 'disabled' : ''}>
            <svg width="13" height="13" viewBox="0 0 20 20" fill="none">
              <path d="M16.5 10a6.5 6.5 0 11-1.9-4.6M16.5 3.5v3.2h-3.2" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/>
            </svg>
            <span>${isSyncing ? '正在同步...' : '一键同步全部'}</span>
          </button>
        </div>
      </div>
    `;
  }

  // Tools Popover
  let toolsPopoverHtml = '';
  if (toolsOpen) {
    const hasDemo = Boolean(stats?.hasDemoData);
    const chromeWarn = systemInfo && systemInfo.chromeFound === false;
    const cacheText = systemInfo?.cacheBytes
      ? `图片缓存 ${formatBytes(systemInfo.cacheBytes)}`
      : isWailsAvailable()
        ? '本地就绪'
        : '预览模式';

    toolsPopoverHtml = `
      <div class="popover-panel tools-popover" role="menu" aria-label="更多工具">
        <button type="button" class="menu-item" data-action="import-file" role="menuitem">
          <span>导入账单 / CSV</span>
        </button>
        <button type="button" class="menu-item" data-action="export-csv" role="menuitem">
          <span>导出当前 CSV</span>
        </button>
        <button type="button" class="menu-item" data-action="open-mobile-modal" role="menuitem">
          <span>手机端访问</span>
        </button>
        <div class="menu-divider"></div>
        <button type="button" class="menu-item ${hasDemo ? 'danger-text' : ''}" data-action="toggle-demo" role="menuitem">
          <span>${hasDemo ? '清除演示数据' : '加载演示数据'}</span>
        </button>
        <div class="menu-divider"></div>
        <div class="tools-diag">
          <div class="diag-row">
            <span class="${chromeWarn ? 'sys-warn' : ''}">${chromeWarn ? '⚠ 未检测到 Chrome' : '✓ Chrome / 内核就绪'}</span>
          </div>
          <div class="diag-row muted num">
            <span>${escapeHtml(cacheText)}</span>
            <span>检索 ${Number(queryMs || 0).toFixed(1)} ms</span>
          </div>
        </div>
      </div>
    `;
  }

  slot.innerHTML = `
    <div class="popover-anchor">
      <button type="button" class="btn-sync-hub ${syncOpen ? 'active' : ''} ${isSyncing ? 'syncing' : ''}" data-action="toggle-popover" data-popover="sync" aria-expanded="${syncOpen}">
        <span class="hub-dots">${dotsHtml}</span>
        ${isSyncing ? '<span class="sync-spinner-xs" aria-hidden="true"></span>' : ''}
        <span class="hub-label">${syncLabel}</span>
      </button>
      ${syncPopoverHtml}
    </div>
    <div class="popover-anchor">
      <button type="button" class="btn-tools-more ${toolsOpen ? 'active' : ''}" data-action="toggle-popover" data-popover="tools" title="导入、导出与诊断" aria-label="更多工具" aria-expanded="${toolsOpen}">⋯</button>
      ${toolsPopoverHtml}
    </div>
  `;
}

// ---------- Row 2: Clean 3-Tab Triage + Quiet Closed + Unified Filter Drawer ----------
function renderStatusTabs() {
  const slot = document.getElementById('status-tabs-slot');
  if (!slot) return;

  const activeStats = state.filteredStats || state.stats;
  const counts = activeStats?.statusCounts || {};
  const inboxCount =
    counts.inbox !== undefined
      ? Number(counts.inbox) || 0
      : (Number(counts.shipping) || 0) + (Number(counts.pending) || 0);
  const receivedCount = Number(counts.received) || 0;
  const knownActiveCount = inboxCount + receivedCount;
  const activeCount =
    counts.active !== undefined
      ? Number(counts.active) || 0
      : getEffectiveStatusCategory() === 'active' && state.filteredStats
        ? Math.max(Number(state.filteredStats.totalItems) || 0, knownActiveCount)
        : knownActiveCount;
  const closedCount = Number(counts.closed) || 0;

  const countFor = (id) => {
    if (id === 'inbox') return inboxCount;
    if (id === 'received') return receivedCount;
    if (id === 'active') return activeCount;
    if (id === 'closed') return closedCount;
    return Number(counts[id]) || 0;
  };

  const primaryTabs = STATUS_TABS.filter((t) => !t.secondary);
  const secondaryTabs = STATUS_TABS.filter((t) => t.secondary);

  const primaryHtml = primaryTabs
    .map((t) => {
      const active = state.statusCategory === t.id;
      const cnt = countFor(t.id);
      return `
        <button type="button" class="status-tab ${active ? 'active' : ''}" data-status-category="${t.id}" role="tab" aria-selected="${active}">
          <span class="status-tab-dot" style="background:${t.dot}"></span>
          <span>${t.label}</span>
          <span class="status-tab-count num">${cnt}</span>
        </button>
      `;
    })
    .join('');

  const secondaryHtml = secondaryTabs
    .map((t) => {
      const active = state.statusCategory === t.id;
      const cnt = countFor(t.id);
      return `
        <button type="button" class="status-tab-secondary ${active ? 'active' : ''}" data-status-category="${t.id}" role="tab" aria-selected="${active}">
          <span>${t.label}</span>
          <span class="status-tab-count num">${cnt}</span>
        </button>
      `;
    })
    .join('');

  slot.innerHTML = `
    <div class="status-tabs-group" role="tablist" aria-label="订单状态分类">
      <div class="status-tabs-track">${primaryHtml}</div>
      <span class="status-tabs-hairline" aria-hidden="true"></span>
      ${secondaryHtml}
    </div>
  `;
}

function getTimeLabel() {
  if (state.timePreset === 'custom' && (state.startDate || state.endDate)) {
    const s = state.startDate ? state.startDate.slice(5) : '';
    const e = state.endDate ? state.endDate.slice(5) : '';
    return `${s || '起'}~${e || '今'}`;
  }
  return TIME_PRESETS.find((t) => t.id === state.timePreset)?.label || '全部时间';
}

function renderColsIconSvg(cols) {
  if (cols === 1) {
    return `<svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
      <rect x="2" y="3" width="12" height="2" rx="0.8" fill="currentColor"/>
      <rect x="2" y="7" width="12" height="2" rx="0.8" fill="currentColor"/>
      <rect x="2" y="11" width="12" height="2" rx="0.8" fill="currentColor"/>
    </svg>`;
  }
  if (cols === 2) {
    return `<svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
      <rect x="2" y="2.5" width="5.2" height="4.8" rx="1" fill="currentColor"/>
      <rect x="8.8" y="2.5" width="5.2" height="4.8" rx="1" fill="currentColor"/>
      <rect x="2" y="8.7" width="5.2" height="4.8" rx="1" fill="currentColor"/>
      <rect x="8.8" y="8.7" width="5.2" height="4.8" rx="1" fill="currentColor"/>
    </svg>`;
  }
  return `<svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
    <rect x="1.8" y="2.5" width="3.3" height="4.8" rx="0.8" fill="currentColor"/>
    <rect x="6.35" y="2.5" width="3.3" height="4.8" rx="0.8" fill="currentColor"/>
    <rect x="10.9" y="2.5" width="3.3" height="4.8" rx="0.8" fill="currentColor"/>
    <rect x="1.8" y="8.7" width="3.3" height="4.8" rx="0.8" fill="currentColor"/>
    <rect x="6.35" y="8.7" width="3.3" height="4.8" rx="0.8" fill="currentColor"/>
    <rect x="10.9" y="8.7" width="3.3" height="4.8" rx="0.8" fill="currentColor"/>
  </svg>`;
}

function renderFacetPills() {
  const slot = document.getElementById('facet-pills-slot');
  if (!slot) return;

  const {
    addresses,
    addressFp,
    platform,
    timePreset,
    startDate,
    endDate,
    sortBy,
    activePopover,
    editingAddressFp,
    stats,
    filteredStats,
    inboxSubFilter
  } = state;
  const activeStats = filteredStats || stats;
  const counts = activeStats?.statusCounts || {};
  const facetAddresses = Array.isArray(activeStats?.addresses) ? activeStats.addresses : addresses;
  const activeFilterCount = getActiveFacetCount();
  const isFilterOpen = activePopover === 'filter';
  const readonlyMobile = isMobileWebMode();

  let filterPopoverHtml = '';
  if (isFilterOpen) {
    // 1. Inbox sub-filter (only when on 待收包裹)
    let inboxSectionHtml = '';
    if (state.statusCategory === 'inbox') {
      const inboxCountMap = {
        '': counts.inbox !== undefined ? Number(counts.inbox) || 0 : (Number(counts.shipping) || 0) + (Number(counts.pending) || 0),
        arrived: Number(counts.arrived) || 0,
        in_transit: counts.in_transit !== undefined ? Number(counts.in_transit) || 0 : Math.max(0, (Number(counts.shipping) || 0) - (Number(counts.arrived) || 0)),
        pending: Number(counts.pending) || 0
      };
      const subBtns = INBOX_SUB_OPTIONS.map((opt) => {
        const cnt = inboxCountMap[opt.id] ?? 0;
        const extraCls = opt.id === 'arrived' && cnt > 0 ? 'arrived-accent' : '';
        return `
        <button type="button" class="filter-chip ${extraCls} ${inboxSubFilter === opt.id ? 'active' : ''}" data-action="select-inbox-sub" data-sub="${opt.id}">
          <span>${opt.label}</span>
          <span class="filter-chip-count num">${cnt}</span>
        </button>
      `;
      }).join('');
      inboxSectionHtml = `
        <div class="filter-section">
          <div class="filter-section-title">包裹进度</div>
          <div class="filter-chips-grid">${subBtns}</div>
        </div>
      `;
    }

    // 2. Time range section
    const timePresetBtns = TIME_PRESETS.filter((t) => t.id !== 'custom')
      .map((t) => `
        <button type="button" class="filter-chip ${timePreset === t.id ? 'active' : ''}" data-time-preset="${t.id}">
          <span>${t.id === 'all' ? '全部' : t.label}</span>
        </button>
      `).join('');

    // 3. Platform section
    const platCountMap = new Map();
    const knownPlatIds = new Set(PLATFORMS.map((p) => p.id));
    const extraPlatIds = [];
    if (activeStats?.platformCounts) {
      for (const [pid, rawCnt] of Object.entries(activeStats.platformCounts)) {
        const cnt = Number(rawCnt) || 0;
        platCountMap.set(pid, cnt);
        if (pid && !knownPlatIds.has(pid) && cnt > 0 && !extraPlatIds.includes(pid)) {
          extraPlatIds.push(pid);
        }
      }
    } else {
      for (const p of activeStats?.platforms || []) {
        const cnt = Number(p.itemCount ?? p.orderCount ?? 0) || 0;
        platCountMap.set(p.platform, cnt);
        if (p.platform && !knownPlatIds.has(p.platform) && cnt > 0 && !extraPlatIds.includes(p.platform)) {
          extraPlatIds.push(p.platform);
        }
      }
    }
    if (platform && !knownPlatIds.has(platform) && !extraPlatIds.includes(platform)) {
      extraPlatIds.push(platform);
    }
    extraPlatIds.sort();
    const displayPlatforms = [...PLATFORMS, ...extraPlatIds.map((pid) => getPlatformMeta(pid))];
    const platBtns = [
      { id: '', label: '全部', color: '', count: null },
      ...displayPlatforms.map((p) => ({ id: p.id, label: p.short, color: p.color, count: platCountMap.get(p.id) || 0 }))
    ].map((o) => `
      <button type="button" class="filter-chip ${platform === o.id ? `active ${escapeHtml(o.id)}` : ''}" data-action="select-platform" data-platform="${escapeHtml(o.id)}">
        ${o.color ? `<span class="nav-dot" style="background:${o.color}"></span>` : ''}
        <span>${escapeHtml(o.label)}</span>
        ${o.count !== null ? `<span class="filter-chip-count num">${o.count}</span>` : ''}
      </button>
    `).join('');

    // 4. Sort section
    const sortBtns = SORT_OPTIONS.map((s) => `
      <button type="button" class="filter-chip ${sortBy === s.id ? 'active' : ''}" data-action="select-sort" data-sort="${s.id}">
        <span>${s.short}</span>
      </button>
    `).join('');

    // 5. Address section (with inline rename + merge chips)
    const addressedItems = facetAddresses.reduce((acc, g) => acc + (Number(g.itemCount) || 0), 0);
    const unaddressedCount = activeStats?.unaddressedItems !== undefined
      ? Number(activeStats.unaddressedItems) || 0
      : Math.max(0, (activeStats?.totalItems || 0) - addressedItems);

    let addressSectionHtml = '';
    if (facetAddresses.length >= 1 || unaddressedCount > 0 || addressFp || addresses.length >= 1) {
      const activeAddr = findAddressGroupByKey(addressFp, facetAddresses, addresses);
      const renderAddrList = [...facetAddresses];
      const existingAliases = collectExistingAliases(addresses, facetAddresses);
      const existingAliasSet = new Set(existingAliases);
      const mergeSuggestions = [...existingAliases];
      for (const preset of ALIAS_PRESETS) {
        if (!existingAliasSet.has(preset)) mergeSuggestions.push(preset);
      }

      const missingSelected =
        addressFp &&
        addressFp !== '__empty__' &&
        !renderAddrList.some((a) => getAddressGroupKey(a) === addressFp || a.fp === addressFp) &&
        activeAddr;

      const missingKey = missingSelected ? getAddressGroupKey(activeAddr) : '';
      const missingRowHtml = missingSelected
        ? `
          <div class="facet-option-row active dimmed">
            <button type="button" class="facet-option-main" data-action="select-address" data-fp="${escapeHtml(missingKey)}" title="${escapeHtml(activeAddr.alias || activeAddr.label || activeAddr.region || '')}">
              <span class="facet-option-label">${escapeHtml(activeAddr.alias || activeAddr.label || activeAddr.region || '已选地址')}</span>
            </button>
            <span class="facet-option-count num">0</span>
          </div>
        `
        : '';

      const addrRows = renderAddrList.map((g) => {
        const key = getAddressGroupKey(g);
        const isSelected = addressFp === key || (addressFp && addressFp === g.fp);
        const isEditing = !readonlyMobile && editingAddressFp === key;
        const displayLabel = g.alias || g.label || g.region || '未知地址';
        let subMeta = '';
        if (g.alias) {
          subMeta = [g.region, g.recipient].filter(Boolean).join(' · ');
        } else if (g.recipient && !displayLabel.includes(g.recipient)) {
          subMeta = g.recipient;
        }
        const mergedCount = Array.isArray(g.fps) ? g.fps.length : 0;
        const mergedBadgeHtml = mergedCount > 1
          ? `<span class="addr-merged-badge" title="已将 ${mergedCount} 处不同平台/格式的地址合并统计">已合并 ${mergedCount} 处</span>`
          : '';
        const cnt = g.itemCount ?? g.orderCount ?? 0;

        if (isEditing) {
          const chipButtons = mergeSuggestions.map((name) => {
            const isExistingTarget = existingAliasSet.has(name) && name !== g.alias;
            const titleAttr = isExistingTarget
              ? ` title="${escapeHtml(`点击合并到已有地址「${name}」`)}"`
              : '';
            return `<button type="button" class="alias-chip${isExistingTarget ? ' existing' : ''}" data-action="pick-alias-preset" data-alias="${escapeHtml(name)}"${titleAttr}>${escapeHtml(name)}</button>`;
          }).join('');
          return `
            <div class="addr-edit-box">
              <div class="addr-edit-sub">${escapeHtml([g.region, g.recipient].filter(Boolean).join(' · ') || displayLabel)}</div>
              <div class="alias-chips-row">${chipButtons}</div>
              <div class="addr-edit-hint">使用相同名称将自动合并统计与筛选</div>
              <div class="addr-edit-input-row">
                <input type="text" id="alias-input" class="alias-input" data-fp="${escapeHtml(key)}" value="${escapeHtml(g.alias || '')}" placeholder="输入自定义名称…" maxlength="16" />
                <button type="button" class="btn-mini primary" data-action="save-address-alias" data-fp="${escapeHtml(key)}">保存</button>
                <button type="button" class="btn-mini" data-action="cancel-address-alias">取消</button>
              </div>
            </div>
          `;
        }

        const subParts = [];
        if (subMeta && subMeta !== displayLabel) {
          subParts.push(`<span class="facet-option-sub">${escapeHtml(subMeta)}</span>`);
        }
        if (mergedBadgeHtml) {
          subParts.push(mergedBadgeHtml);
        }
        const subLineHtml = subParts.length
          ? `<span class="facet-option-sub-line">${subParts.join('')}</span>`
          : '';

        return `
          <div class="facet-option-row ${isSelected ? 'active' : ''}">
            <button type="button" class="facet-option-main" data-action="select-address" data-fp="${escapeHtml(key)}" title="${escapeHtml(displayLabel)}">
              <span class="facet-option-label">${escapeHtml(displayLabel)}</span>
              ${subLineHtml}
            </button>
            <span class="facet-option-count num">${cnt}</span>
            ${readonlyMobile ? '' : `<button type="button" class="btn-inline-rename" data-action="edit-address-alias" data-fp="${escapeHtml(key)}">改名</button>`}
          </div>
        `;
      }).join('');

      const emptyRowHtml = unaddressedCount > 0
        ? `
          <button type="button" class="facet-option-single ${addressFp === '__empty__' ? 'active' : ''}" data-action="select-address" data-fp="__empty__">
            <span>未识别地址</span>
            <span class="facet-option-count num">${unaddressedCount}</span>
          </button>
        `
        : '';

      const emptyHintHtml =
        !missingRowHtml && renderAddrList.length === 0 && unaddressedCount === 0
          ? `<div class="facet-empty-hint">当前条件下暂无收货地址</div>`
          : '';

      addressSectionHtml = `
        <div class="filter-section">
          <div class="filter-section-title">收货地址</div>
          <div class="filter-addr-list">
            <button type="button" class="facet-option-single ${!addressFp ? 'active' : ''}" data-action="select-address" data-fp="">
              <span>全部地址</span>
            </button>
            ${missingRowHtml}${addrRows}${emptyHintHtml}${emptyRowHtml}
          </div>
        </div>
      `;
    }

    filterPopoverHtml = `
      <div class="popover-panel filter-popover" role="dialog" aria-label="筛选与排序">
        <div class="filter-popover-header">
          <span class="popover-title">筛选与排序</span>
          <button type="button" class="filter-close-btn" data-action="close-popover" aria-label="关闭">×</button>
        </div>
        <div class="filter-popover-body">
          ${inboxSectionHtml}
          <div class="filter-section">
            <div class="filter-section-title">时间</div>
            <div class="filter-chips-grid">${timePresetBtns}</div>
            <div class="time-custom-inline">
              <input type="date" id="start-date" class="date-input" value="${escapeHtml(startDate)}" aria-label="开始日期" />
              <span class="date-sep">至</span>
              <input type="date" id="end-date" class="date-input" value="${escapeHtml(endDate)}" aria-label="结束日期" />
              <button type="button" class="btn-mini primary" data-action="apply-custom-dates">应用</button>
            </div>
          </div>
          <div class="filter-section">
            <div class="filter-section-title">平台</div>
            <div class="filter-chips-grid">${platBtns}</div>
          </div>
          <div class="filter-section">
            <div class="filter-section-title">排序</div>
            <div class="filter-chips-grid">${sortBtns}</div>
          </div>
          ${addressSectionHtml}
        </div>
        <div class="filter-popover-footer">
          <button type="button" class="btn-mini" data-action="reset-facets" ${activeFilterCount === 0 ? 'disabled' : ''}>重置筛选</button>
          <button type="button" class="btn-mini primary" data-action="close-popover">完成</button>
        </div>
      </div>
    `;
  }

  const filterBtnLabel = activeFilterCount > 0 ? `筛选 · ${activeFilterCount}` : '筛选';
  const filterTriggerHtml = `
    <div class="popover-anchor">
      <button type="button" class="btn-filter-trigger ${activeFilterCount > 0 || isFilterOpen ? 'active' : ''}" data-action="toggle-popover" data-popover="filter" aria-expanded="${isFilterOpen}">
        <svg width="13" height="13" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <path d="M2 3.5h12M4.5 8h7M6.5 12.5h3" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/>
        </svg>
        <span class="num">${filterBtnLabel}</span>
        <span class="caret">▾</span>
      </button>
      ${filterPopoverHtml}
    </div>
  `;

  const colsTitles = { 1: '1列列表视图', 2: '2列网格视图', 3: '3列紧凑网格' };
  const colsHtml = `
    <div class="cols-switcher icon-only" role="group" aria-label="布局切换">
      ${[1, 2, 3].map((n) => `
        <button type="button" class="cols-btn icon-btn ${state.gridCols === n ? 'active' : ''}" data-action="set-cols" data-cols="${n}" title="${colsTitles[n]}" aria-label="${colsTitles[n]}" aria-pressed="${state.gridCols === n}">
          ${renderColsIconSvg(n)}
        </button>
      `).join('')}
    </div>
  `;

  slot.innerHTML = `${filterTriggerHtml}${colsHtml}`;
  renderActiveChips();
}

function renderActiveChips() {
  const slot = document.getElementById('active-chips-slot');
  if (!slot) return;

  const chips = [];
  const smartSearch = isSmartGlobalSearchActive();

  if (smartSearch) {
    chips.push(`<span class="search-scope-note">已在全部有效订单中搜索</span>`);
  }

  if (state.statusCategory === '') {
    chips.push(`
      <button type="button" class="active-chip" data-action="clear-filter" data-filter="allScope">
        <span>含已退/取消</span>
        <span class="active-chip-x">×</span>
      </button>
    `);
  }

  if (state.statusCategory === 'inbox' && state.inboxSubFilter) {
    const subLabel = INBOX_SUB_OPTIONS.find((o) => o.id === state.inboxSubFilter)?.label || state.inboxSubFilter;
    chips.push(`
      <button type="button" class="active-chip" data-action="clear-filter" data-filter="inboxSub">
        <span>${escapeHtml(subLabel)}</span>
        <span class="active-chip-x">×</span>
      </button>
    `);
  }

  if (state.timePreset !== 'all' || state.startDate || state.endDate) {
    chips.push(`
      <button type="button" class="active-chip" data-action="clear-filter" data-filter="time">
        <span>${escapeHtml(getTimeLabel())}</span>
        <span class="active-chip-x">×</span>
      </button>
    `);
  }

  if (state.addressFp) {
    const activeStats = state.filteredStats || state.stats;
    const activeAddr = findAddressGroupByKey(state.addressFp, activeStats?.addresses, state.addresses);
    const addrLabel = state.addressFp === '__empty__'
      ? '未识别地址'
      : activeAddr
        ? (activeAddr.alias || activeAddr.label || '已选地址')
        : state.addressFp.startsWith('alias:')
          ? state.addressFp.slice(6)
          : '已选地址';
    chips.push(`
      <button type="button" class="active-chip" data-action="clear-filter" data-filter="address">
        <span>📍 ${escapeHtml(addrLabel)}</span>
        <span class="active-chip-x">×</span>
      </button>
    `);
  }

  if (state.platform) {
    const meta = getPlatformMeta(state.platform);
    chips.push(`
      <button type="button" class="active-chip ${escapeHtml(state.platform)}" data-action="clear-filter" data-filter="platform">
        <span>${escapeHtml(meta.short)}</span>
        <span class="active-chip-x">×</span>
      </button>
    `);
  }

  if (state.sortBy !== 'time_desc') {
    const activeSort = SORT_OPTIONS.find((s) => s.id === state.sortBy);
    chips.push(`
      <button type="button" class="active-chip" data-action="clear-filter" data-filter="sort">
        <span>${escapeHtml(activeSort?.short || state.sortBy)}</span>
        <span class="active-chip-x">×</span>
      </button>
    `);
  }

  const removableCount = chips.length - (smartSearch ? 1 : 0);
  if (chips.length === 0) {
    slot.innerHTML = '';
    slot.hidden = true;
    return;
  }

  const clearAllBtn = removableCount > 0
    ? `<button type="button" class="active-chips-clear" data-action="reset-facets">清空</button>`
    : '';

  slot.hidden = false;
  slot.innerHTML = `<div class="active-chips-row">${chips.join('')}${clearAllBtn}</div>`;
}

function renderSearchMeta() {
  const clearBtn = document.getElementById('clear-search-btn');
  if (clearBtn) {
    clearBtn.hidden = !state.query;
  }
}

function renderStatsSlot() {
  const slot = document.getElementById('stats-slot');
  if (!slot) return;
  const effectiveCat = getEffectiveStatusCategory();
  const isFiltered = hasAnyActiveFacetOrQuery();
  const selectedMonth = getSelectedChartMonth(state.startDate, state.endDate);
  const keepMultiMonth =
    Boolean(selectedMonth) &&
    state.chartMonthlySeries.length > 1 &&
    state.chartMonthlySeriesKey === getChartContextKey();

  slot.innerHTML = renderStatsStrip(state.filteredStats || state.stats, state.statsExpanded, isFiltered, {
    statusCategory: effectiveCat,
    chartScaleMode: state.chartScaleMode,
    selectedMonth,
    chartMonthly: keepMultiMonth ? state.chartMonthlySeries : null
  });
}

function renderSyncBanner() {
  const slot = document.getElementById('sync-banner-slot');
  if (!slot) return;

  const entries = Array.from(state.syncProgressMap.values());
  if (entries.length === 0) {
    slot.innerHTML = '';
    return;
  }

  const anyActive = entries.some((p) => !p.done);
  const anyError = entries.some((p) => Boolean(p.error));

  const rowsHtml = entries
    .map((p) => {
      const meta = p.platform ? getPlatformMeta(p.platform) : null;
      const badgeHtml = meta ? `<span class="platform-badge ${meta.id}">${meta.short}</span>` : '';
      const msgText = escapeHtml(p.error || p.message || '正在处理...');
      const metrics = `第 ${p.page || 0} 页 · 抓取 ${p.fetched || 0} · 新增 ${p.inserted || 0} · 更新 ${p.updated || 0}`;
      const authRecoverBtn =
        p.stage === 'auth_required' && p.platform
          ? `<button type="button" class="btn-auth-recover" data-action="auth-recover" data-platform="${escapeHtml(p.platform)}">打开验证窗口</button>`
          : '';

      return `
        <div class="sync-banner-row">
          <div class="sync-banner-left">
            ${!p.done ? '<div class="sync-spinner" aria-hidden="true"></div>' : ''}
            <div class="sync-banner-info">
              <div class="sync-banner-title">
                ${badgeHtml}
                <span>${msgText}</span>
                ${authRecoverBtn}
              </div>
            </div>
          </div>
          <span class="sync-metrics num">${metrics}</span>
        </div>
      `;
    })
    .join('');

  slot.innerHTML = `
    <div class="sync-banner ${anyError ? 'error' : ''}">
      ${rowsHtml}
      ${anyActive ? '<div class="sync-banner-actions"><button type="button" class="btn-cancel-sync" data-action="cancel-sync">取消</button></div>' : ''}
    </div>
  `;
}

function renderThumbFallbackSvg() {
  return `
    <span class="order-thumb-fallback" aria-hidden="true">
      <svg width="24" height="24" viewBox="0 0 24 24" fill="none">
        <rect x="4" y="5" width="16" height="14" rx="2" stroke="currentColor" stroke-width="1.5"/>
        <circle cx="9" cy="10" r="1.5" fill="currentColor"/>
        <path d="M5 17l4.5-4.5 3.5 3.5 2.5-2.5L19 17" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/>
      </svg>
    </span>
  `;
}

function renderGiftStrip(item, query) {
  const gifts = Array.isArray(item.giftTitles) ? item.giftTitles.filter(Boolean) : [];
  if (gifts.length === 0) return '';
  const itemKey = String(item.id);
  const expanded = state.expandedGifts.has(itemKey);
  const previewNames = gifts.slice(0, 2).join('、') + (gifts.length > 2 ? '…' : '');
  const listHtml = expanded
    ? `<ul class="gift-strip-list">${gifts
        .map((g, i) => `<li><span class="gift-strip-idx num">${i + 1}.</span><span class="gift-strip-item-text">${highlightText(g, query)}</span></li>`)
        .join('')}</ul>`
    : '';
  return `
    <div class="gift-strip ${expanded ? 'expanded' : ''}" data-gift-card-id="${escapeHtml(itemKey)}">
      <button type="button" class="gift-strip-toggle" data-action="toggle-gifts" data-id="${escapeHtml(itemKey)}" aria-expanded="${expanded}">
        <span class="gift-strip-badge">赠品 ×${gifts.length}</span>
        <span class="gift-strip-preview">${highlightText(previewNames, query)}</span>
        <span class="gift-strip-caret">${expanded ? '收起 ▴' : '展开 ▾'}</span>
      </button>
      ${listHtml}
    </div>
  `;
}

function renderExchangeNotes(item, query) {
  const notes = Array.isArray(item.exchangeNotes) ? item.exchangeNotes.filter(Boolean) : [];
  if (notes.length === 0) return '';
  return `
    <div class="exchange-notes">
      ${notes
        .map(
          (note) => `
            <div class="exchange-note-row">
              <span class="exchange-note-badge">售后换新</span>
              <span class="exchange-note-text num">${highlightText(note, query)}</span>
            </div>
          `
        )
        .join('')}
    </div>
  `;
}

function formatRelativeETA(etaDateStr) {
  const s = String(etaDateStr || '').trim();
  const m = s.match(/^(\d{4})-(\d{2})-(\d{2})/);
  if (!m) return null;
  const target = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]));
  if (Number.isNaN(target.getTime())) return null;
  const now = new Date();
  const today = new Date(now.getFullYear(), now.getMonth(), now.getDate());
  const diffDays = Math.round((target.getTime() - today.getTime()) / 86400000);
  const md = `${Number(m[2])}/${Number(m[3])}`;

  if (diffDays === 0) return { text: '预计今天到', soon: true, arrived: false };
  if (diffDays === 1) return { text: '预计明天到', soon: true, arrived: false };
  if (diffDays === 2) return { text: '预计后天到', soon: true, arrived: false };
  if (diffDays >= 3 && diffDays <= 7) return { text: `预计 ${diffDays} 天后到（${md}）`, soon: false, arrived: false };
  if (diffDays > 7) return { text: `预计 ${Number(m[2])}月${Number(m[3])}日到`, soon: false, arrived: false };
  return { text: `预计已到（${md}）`, soon: false, arrived: true };
}

function getElapsedOrderDays(orderTimeStr) {
  const s = String(orderTimeStr || '').trim();
  const m = s.match(/^(\d{4})-(\d{2})-(\d{2})/);
  if (!m) return 0;
  const d = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]));
  if (Number.isNaN(d.getTime())) return 0;
  const now = new Date();
  const today = new Date(now.getFullYear(), now.getMonth(), now.getDate());
  return Math.max(0, Math.round((today.getTime() - d.getTime()) / 86400000));
}

function renderPickupCodeStrip(item) {
  const code = String(item.pickupCode || '').trim();
  const statusCat = item.statusCategory || '';
  if (!code || item.userReceived || statusCat === 'closed') return '';
  const station = String(item.pickupStation || '').trim();
  return `
    <div class="pickup-code-row">
      <button
        type="button"
        class="pickup-code-pill"
        data-action="copy-pickup-code"
        data-pickup-code="${escapeHtml(code)}"
        title="点击复制取件码"
      >
        <span class="pickup-code-tag">🔑 取件码</span>
        <strong class="pickup-code-val num">${escapeHtml(code)}</strong>
        ${station ? `<span class="pickup-code-station">${escapeHtml(station)}</span>` : ''}
        <span class="pickup-code-copy">复制</span>
      </button>
    </div>
  `;
}

function renderDeliveryStatus(item) {
  const statusCat = item.statusCategory || '';
  const rawStatus = (item.status || '').trim();
  const rawHint = (item.deliveryHint || '').trim();
  const pickupCode = (item.pickupCode || '').trim();
  const isUserReceived = Boolean(item.userReceived);
  const etaInfo = !isUserReceived && statusCat !== 'closed' && statusCat !== 'received'
    ? formatRelativeETA(item.etaDate)
    : null;

  let icon = '';
  let badgeText = rawStatus;
  let badgeClass = statusCat || 'pending';

  if (statusCat === 'shipping') {
    const isDeliveredAtDoor =
      rawStatus === '已完成' ||
      /(已送达|已签收|已取件)/.test(`${rawStatus} ${rawHint}`);
    const isArrivedOrPickup =
      Boolean(pickupCode) ||
      isDeliveredAtDoor ||
      /(自提|驿站|代收|派送|丰巢|快递柜|待取件)/.test(`${rawStatus} ${rawHint}`);
    if (pickupCode) {
      icon = '📦';
      badgeText = '已到站 · 待取件';
      badgeClass = 'shipping arrived';
    } else if (isDeliveredAtDoor) {
      icon = '📦';
      const hasSpecificHint =
        /(已送达|已签收|已取件)/.test(rawHint) &&
        rawHint !== '已签收' &&
        rawHint !== '已送达';
      badgeText = hasSpecificHint ? rawHint : '已送达 · 待确认';
      badgeClass = 'shipping arrived';
    } else if (etaInfo) {
      icon = etaInfo.arrived ? '📦' : '🚚';
      badgeText = etaInfo.text;
      badgeClass = etaInfo.soon ? 'shipping eta-soon' : (etaInfo.arrived ? 'shipping arrived' : 'shipping');
    } else if (isArrivedOrPickup) {
      icon = '📦';
      badgeText = rawStatus === '请上门自提' ? '已到站 · 待自提' : (rawStatus || '待取件');
      badgeClass = 'shipping arrived';
    } else {
      icon = '🚚';
      const isGenericWait = /^(待收货|等待收货|卖家已发货|等待买家确认收货)$/.test(rawStatus);
      const concreteStage = rawHint && !/^(待收货|等待收货)$/.test(rawHint) ? rawHint : '';
      const elapsed = getElapsedOrderDays(item.orderTime);
      if (isGenericWait) {
        const baseStage = concreteStage || '运输中';
        badgeText = elapsed >= 1 && !/(预计|承诺)/.test(baseStage) ? `${baseStage} · 已发 ${elapsed} 天` : baseStage;
      } else {
        badgeText = rawStatus || concreteStage || '运输中';
      }
    }
  } else if (statusCat === 'pending') {
    if (etaInfo) {
      icon = '⏳';
      badgeText = `${rawStatus || '待发货'} · ${etaInfo.text}`;
      badgeClass = 'pending';
    } else {
      icon = '⏳';
      badgeText = rawStatus || '待发货';
    }
  } else if (statusCat === 'received') {
    if (rawStatus.includes('部分退款')) {
      icon = '↩';
      badgeText = rawStatus;
      badgeClass = 'received partial-refund';
    } else {
      icon = '✓';
      badgeText = isUserReceived ? '已归档' : (rawStatus || '已签收');
    }
  } else if (statusCat === 'closed') {
    const isRefundStatus = /(退货|退款|退换)/.test(rawStatus) || Boolean(item.userRefunded);
    if (isRefundStatus) {
      icon = '↩';
      badgeText = rawStatus || '退货退款';
      badgeClass = 'closed refunded';
    } else {
      icon = '';
      badgeText = rawStatus || '已取消';
      badgeClass = 'closed';
    }
  } else {
    icon = '';
    badgeText = rawStatus || '已完成';
    badgeClass = 'received';
  }

  const showHint =
    Boolean(rawHint) &&
    rawHint !== badgeText &&
    !badgeText.includes(rawHint) &&
    !(/(已送达|已签收|已取件)/.test(badgeText) && /^(已签收|已送达)$/.test(rawHint)) &&
    !(etaInfo && /(预计|承诺)/.test(rawHint)) &&
    !(pickupCode && /取件码/.test(rawHint)) &&
    statusCat !== 'closed' &&
    !pickupCode;

  const manualTagHtml =
    statusCat === 'received' && isUserReceived
      ? '<span class="manual-received-tag">已手动确认</span>'
      : statusCat === 'closed' && item.userRefunded
        ? '<span class="manual-refund-tag">已手动标记</span>'
        : '';

  const hintHtml = showHint
    ? `<span class="delivery-hint-text" title="${escapeHtml(rawHint)}">${escapeHtml(rawHint)}</span>`
    : '';

  return `
    <span class="delivery-status-badge ${escapeHtml(badgeClass)}">
      ${icon ? `<span class="delivery-status-icon" aria-hidden="true">${icon}</span>` : ''}
      <span>${escapeHtml(badgeText)}</span>
    </span>
    ${manualTagHtml}
    ${hintHtml}
  `;
}

function renderOrderCard(item, query) {
  const meta = getPlatformMeta(item.platform);
  const imgUrl = getCachedImageUrl(item.imageUrl);
  const titleHtml = highlightText(item.title || '未命名商品', query);
  const rawShopName = (item.shopName || '').trim();
  const shopHtml = rawShopName ? highlightText(rawShopName, query) : '';
  const skuHtml = item.sku ? `<span class="sku-pill" title="${escapeHtml(item.sku)}">${highlightText(item.sku, query)}</span>` : '';
  const qty = Number(item.quantity) || 1;
  const qtyHtml = `<span class="qty-pill num">×${qty}</span>`;
  const demoHtml = item.isDemo ? '<span class="demo-pill">演示</span>' : '';
  const statusCat = item.statusCategory || '';
  const isClosed = statusCat === 'closed';
  const orderItemCount = Number(item.orderItemCount) || 1;
  const giftTitles = Array.isArray(item.giftTitles) ? item.giftTitles.filter(Boolean) : [];
  const totalAmt = Number(item.totalAmount || item.price || 0);
  const itemPrice = Number(item.price || 0);
  const targetUrl = item.orderUrl || item.itemUrl || '';
  const zeroKind = String(item.zeroOrderKind || '');
  const originOrderId = String(item.originOrderId || '');

  const isInOrderGift = itemPrice <= 0 && Boolean(item.orderHasPricedItems);
  const isZeroShell = Boolean(zeroKind) || isInOrderGift;
  const isRefunded = isClosed && (/(退货|退款|退换)/.test(item.status || '') || Boolean(item.userRefunded));
  const canMarkReceived = !isMobileWebMode() && statusCat !== 'received' && statusCat !== 'closed' && !isZeroShell;
  const canUndoReceived = !isMobileWebMode() && statusCat === 'received' && Boolean(item.userReceived);
  const canMarkRefunded = !isMobileWebMode() && !isClosed && !isZeroShell;
  const canUndoRefunded = !isMobileWebMode() && isClosed && Boolean(item.userRefunded);

  let kindBadgeHtml = '';
  if (zeroKind === 'exchange') {
    kindBadgeHtml = '<span class="zero-kind-badge exchange">换货补发</span>';
  } else if (zeroKind === 'service') {
    kindBadgeHtml = '<span class="zero-kind-badge service">售后/维修</span>';
  } else if (zeroKind === 'companion' || isInOrderGift) {
    kindBadgeHtml = '<span class="gift-badge">赠品</span>';
  }

  const giftStripHtml = !isZeroShell ? renderGiftStrip(item, query) : '';
  const exchangeNotesHtml = !isZeroShell ? renderExchangeNotes(item, query) : '';

  const isMultiPaidItem =
    (orderItemCount > 1 && giftTitles.length === 0) ||
    (orderItemCount > 1 && orderItemCount - giftTitles.length > 1) ||
    (orderItemCount > 1 && itemPrice > 0 && totalAmt > itemPrice * qty + 0.01);

  let amountLabel = isClosed ? (isRefunded ? '已退实付' : '已取消') : '实付';
  let amountLabelClass = isRefunded ? 'refunded' : '';
  let displayAmountText = `¥${formatAmount(totalAmt)}`;
  let amountExtraClass = isClosed ? (isRefunded ? 'closed refunded' : 'closed') : '';
  let subPriceHtml = '';

  if (zeroKind === 'exchange') {
    amountLabel = '换货补发';
    amountLabelClass = 'zero-shell';
    displayAmountText = '¥0.00';
    amountExtraClass = isClosed ? 'closed gift' : 'gift';
    subPriceHtml = originOrderId
      ? `<span class="order-sub-price num">原单 ${escapeHtml(originOrderId)}</span>`
      : `<span class="order-sub-price">售后换新/补发</span>`;
  } else if (zeroKind === 'service') {
    amountLabel = '售后/维修';
    amountLabelClass = 'zero-shell';
    displayAmountText = '¥0.00';
    amountExtraClass = isClosed ? 'closed gift' : 'gift';
    subPriceHtml = originOrderId
      ? `<span class="order-sub-price num">关联原单 ${escapeHtml(originOrderId)}</span>`
      : `<span class="order-sub-price">售后服务单</span>`;
  } else if (zeroKind === 'companion' || isInOrderGift) {
    amountLabel = isClosed ? '赠品(已退)' : '赠品';
    amountLabelClass = 'gift';
    displayAmountText = '¥0.00';
    amountExtraClass = isClosed ? 'closed gift' : 'gift';
    if (isInOrderGift && totalAmt > 0) {
      subPriceHtml = `<span class="order-sub-price num">随单附赠（主单 ¥${formatAmount(totalAmt)}）</span>`;
    } else if (originOrderId) {
      subPriceHtml = `<span class="order-sub-price num">随单附赠（原单 ${escapeHtml(originOrderId)}）</span>`;
    } else {
      subPriceHtml = `<span class="order-sub-price">随单附赠</span>`;
    }
  } else if (isMultiPaidItem) {
    if (itemPrice > 0) {
      const lineTotal = itemPrice * qty;
      amountLabel = isClosed ? (isRefunded ? '本件已退' : '本件已取消') : (qty > 1 ? `本项(${qty}件)` : '本件');
      displayAmountText = `¥${formatAmount(lineTotal)}`;
      subPriceHtml = qty > 1
        ? `<span class="order-sub-price num">单价 ¥${formatAmount(itemPrice)}（合单实付：¥${formatAmount(totalAmt)}）</span>`
        : `<span class="order-sub-price num">（合单实付：¥${formatAmount(totalAmt)}）</span>`;
    } else {
      amountLabel = isClosed ? (isRefunded ? '合单已退' : '合单已取消') : '合单实付';
    }
  } else if (itemPrice > 0) {
    if (qty > 1) {
      subPriceHtml = `<span class="order-sub-price num">单价 ¥${formatAmount(itemPrice)}</span>`;
    } else if (totalAmt > itemPrice + 0.01) {
      subPriceHtml = `<span class="order-sub-price num">商品 ¥${formatAmount(itemPrice)}（含运费/服务费）</span>`;
    }
  }
  if (!isClosed && statusCat === 'received' && String(item.status || '').includes('部分退款') && !subPriceHtml) {
    subPriceHtml = `<span class="order-sub-price">（含部分退款）</span>`;
  }

  const resolvedAddrFp = item.addressFp ? resolveAddressFilterKey(item.addressFp) : '';
  const isAddrPillActive = Boolean(
    item.addressFp && (state.addressFp === item.addressFp || state.addressFp === resolvedAddrFp)
  );
  const addressPillHtml = item.addressFp
    ? `<button type="button" class="address-pill ${isAddrPillActive ? 'active' : ''}" data-action="filter-address" data-fp="${escapeHtml(resolvedAddrFp)}" title="点击按此收货地址筛选">📍 ${escapeHtml(item.addressLabel || '收货地址')}</button>`
    : '';

  const receiveControlHtml = canMarkReceived
    ? `
      <div class="mark-received-wrap">
        <span class="enter-hint-pill" aria-hidden="true">按 Enter 已收到</span>
        <button
          type="button"
          class="btn-mark-received"
          data-action="mark-received"
          data-id="${escapeHtml(item.id)}"
          title="标记已收到并归档 (悬停按 Enter)"
          aria-label="标记已收到并归档"
        >
          <svg width="18" height="18" viewBox="0 0 20 20" fill="none" aria-hidden="true">
            <path d="M4.5 10.5L8.2 14.2L15.8 6.4" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/>
          </svg>
        </button>
      </div>
    `
    : canUndoReceived
      ? `
        <button
          type="button"
          class="btn-undo-received"
          data-action="unmark-received"
          data-id="${escapeHtml(item.id)}"
          title="移回待收包裹"
          aria-label="移回待收包裹"
        >
          <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
            <path d="M4 6.5H10.2C11.9 6.5 13.2 7.8 13.2 9.5C13.2 11.2 11.9 12.5 10.2 12.5H6.5M4 6.5L6.5 4M4 6.5L6.5 9" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"/>
          </svg>
        </button>
      `
      : '';

  return `
    <article
      class="order-card ${isClosed ? 'is-closed' : ''} ${isZeroShell ? 'is-gift' : ''} ${canMarkReceived ? 'can-receive' : ''}"
      data-id="${escapeHtml(item.id)}"
      data-can-receive="${canMarkReceived ? '1' : '0'}"
    >
      <div class="order-card-header">
        <div class="order-header-left">
          <span class="platform-badge ${meta.id}">${meta.short}</span>
          ${renderDeliveryStatus(item)}
          ${demoHtml}
        </div>
        <div class="order-header-right">
          <span class="order-time num" title="${escapeHtml(formatOrderDate(item.orderTime))}">${escapeHtml(formatShortOrderDate(item.orderTime))}</span>
          ${receiveControlHtml}
        </div>
      </div>

      <div class="order-card-body">
        <div class="order-thumb-wrap">
          ${
            imgUrl
              ? `<img class="order-thumb" src="${escapeHtml(imgUrl)}" alt="" loading="lazy" decoding="async" data-img-fallback="1" />`
              : renderThumbFallbackSvg()
          }
        </div>

        <div class="order-info">
          ${renderPickupCodeStrip(item)}
          <div class="order-title">${titleHtml}</div>
          <div class="order-tags">
            ${kindBadgeHtml}
            ${addressPillHtml}
            ${skuHtml}
            ${qtyHtml}
            ${
              item.orderId
                ? `<button type="button" class="order-id-copy num" data-action="copy-order-id" data-order-id="${escapeHtml(item.orderId)}" title="点击复制订单号">单号 ${highlightText(item.orderId, query)}</button>`
                : ''
            }
          </div>
          ${giftStripHtml}
          ${exchangeNotesHtml}
        </div>
      </div>

      <div class="order-card-footer">
        <div class="order-footer-left">
          <div class="order-amount-block">
            <span class="amount-label ${amountLabelClass}">${amountLabel}</span>
            <span class="order-amount num ${amountExtraClass}">${displayAmountText}</span>
          </div>
          ${subPriceHtml}
        </div>
        <div class="order-footer-right">
          ${shopHtml ? `<span class="shop-name-muted" title="${escapeHtml(rawShopName)}">${shopHtml}</span>` : ''}
          ${
            canUndoRefunded
              ? `<button type="button" class="btn-card-action undo-refund-subtle" data-action="unmark-refunded" data-id="${escapeHtml(item.id)}" title="撤销手动退货退款标记">撤销退货</button>`
              : ''
          }
          ${targetUrl ? `<button type="button" class="btn-card-action primary-subtle" data-action="open-url" data-url="${escapeHtml(targetUrl)}">去原平台 ↗</button>` : ''}
          ${
            canMarkRefunded
              ? `<button type="button" class="btn-card-icon-refund" data-action="mark-refunded" data-id="${escapeHtml(item.id)}" title="标记为退货退款（实付划杠并移入已退/取消）" aria-label="标记为退货退款">
                  <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
                    <path d="M5.5 4.2L2.5 7.2L5.5 10.2M3 7.2H9.8C11.8 7.2 13.3 8.7 13.3 10.6C13.3 11.7 12.8 12.6 12 13.2" stroke="currentColor" stroke-width="1.45" stroke-linecap="round" stroke-linejoin="round"/>
                  </svg>
                </button>`
              : ''
          }
          ${
            isMobileWebMode()
              ? ''
              : `<button type="button" class="btn-card-icon-del" data-action="delete-order" data-id="${escapeHtml(item.id)}" title="删除此条记录" aria-label="删除">
                  <svg width="14" height="14" viewBox="0 0 16 16" fill="none">
                    <path d="M3.5 4.5h9M6 4.5V3h4v1.5M5 4.5v8h6v-8" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"/>
                  </svg>
                </button>`
          }
        </div>
      </div>
    </article>
  `;
}

function buildLoadMoreHtml() {
  const hasMore = state.items.length < state.total;
  if (hasMore) {
    return `
      <div class="load-more-wrap" id="load-more-wrap">
        <button type="button" class="btn-load-more" data-action="load-more" ${state.loadingMore ? 'disabled' : ''}>
          ${state.loadingMore ? '加载中...' : `加载更多（每次 ${PAGE_SIZE} 条）`}
        </button>
        <span class="load-more-hint num">已显示 ${state.items.length} / ${state.total} 条</span>
      </div>
    `;
  }
  return `<div class="load-more-wrap" id="load-more-wrap"><span class="load-more-hint num">已全部显示 ${state.total} 条记录</span></div>`;
}

function renderOrdersSlot() {
  const slot = document.getElementById('orders-slot');
  if (!slot) return;

  // F-07: Mobile disconnect / 401 recovery card
  if (isMobileWebMode() && state.mobileError) {
    slot.innerHTML = `
      <div class="empty-state disconnect-card">
        <div class="empty-icon warn">
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none">
            <path d="M12 9v4m0 4h.01M10.29 3.86L1.82 18a2 2 0 001.71 3h16.94a2 2 0 001.71-3L13.71 3.86a2 2 0 00-3.42 0z" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/>
          </svg>
        </div>
        <div class="empty-title">桌面端服务已断开或令牌已失效</div>
        <div class="empty-desc">桌面端服务已断开或令牌已失效，请在电脑端重新扫码打开</div>
        <div class="empty-actions">
          <button type="button" class="btn-empty-primary" data-action="retry-mobile">重试连接</button>
        </div>
      </div>
    `;
    return;
  }

  if (state.loading && state.items.length === 0) {
    slot.innerHTML = `<div class="empty-state"><div class="empty-desc">正在检索订单...</div></div>`;
    return;
  }

  if (state.items.length === 0) {
    const activeStats = state.filteredStats || state.stats;
    const counts = activeStats?.statusCounts || {};
    const receivedCount = Number(counts.received) || 0;
    const closedCount = Number(counts.closed) || 0;
    const effectiveCat = getEffectiveStatusCategory();

    // F-01: No Fake 0 Results
    if (state.query.trim() && state.total === 0 && state.relaxedTotal > 0) {
      const isDefaultActiveScope = effectiveCat === 'active';
      const onlyActiveFilter =
        isDefaultActiveScope && !state.platform && !state.addressFp && !state.startDate && !state.endDate;
      const titleText = onlyActiveFilter ? '有效订单中无匹配' : '当前筛选无结果';
      const descHtml = onlyActiveFilter
        ? `有效订单中未找到匹配，但在全部含退款/取消订单中有 <strong class="num">${state.relaxedTotal}</strong> 条匹配`
        : `当前筛选无结果，但在全部订单（含退款/取消、全部平台/时间）中有 <strong class="num">${state.relaxedTotal}</strong> 条匹配`;
      const btnText = isDefaultActiveScope ? '在全部含退款订单中搜索' : '一键查看全部匹配';

      slot.innerHTML = `
        <div class="empty-state">
          <div class="empty-icon">
            <svg width="22" height="22" viewBox="0 0 24 24" fill="none">
              <circle cx="11" cy="11" r="7" stroke="currentColor" stroke-width="1.8"/>
              <path d="M16.5 16.5L21 21" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/>
            </svg>
          </div>
          <div class="empty-title">${titleText}</div>
          <div class="empty-desc">${descHtml}</div>
          <div class="empty-actions">
            <button type="button" class="btn-empty-primary" data-action="relax-filters">${btnText}</button>
          </div>
        </div>
      `;
      return;
    }

    if (hasAnyActiveFacetOrQuery()) {
      slot.innerHTML = `
        <div class="empty-state">
          <div class="empty-icon">
            <svg width="22" height="22" viewBox="0 0 24 24" fill="none">
              <circle cx="11" cy="11" r="7" stroke="currentColor" stroke-width="1.8"/>
              <path d="M16.5 16.5L21 21" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/>
            </svg>
          </div>
          <div class="empty-title">没有找到匹配的订单</div>
          <div class="empty-desc">尝试缩短关键词、放宽筛选条件，或切换到「全部有效」查看所有历史订单。</div>
          <div class="empty-actions">
            <button type="button" class="btn-empty-secondary" data-action="reset-filters">重置全部筛选</button>
          </div>
        </div>
      `;
      return;
    }

    // Warm Inbox-Zero empty state when all parcels are archived
    if (state.statusCategory === 'inbox' && receivedCount > 0) {
      slot.innerHTML = `
        <div class="empty-state inbox-clear-card">
          <div class="empty-icon success">
            <svg width="24" height="24" viewBox="0 0 24 24" fill="none">
              <path d="M5.5 12.5L9.8 16.8L18.5 7.5" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/>
            </svg>
          </div>
          <div class="empty-title">太棒了，所有包裹都已签收归档</div>
          <div class="empty-desc">当前没有待收包裹，已有 <strong class="num">${receivedCount}</strong> 条订单安静收好在「已归档」中，随时在顶部搜索框一搜即达。</div>
          <div class="empty-actions">
            <button type="button" class="btn-empty-primary" data-status-category="received">查看已归档订单</button>
            <button type="button" class="btn-empty-secondary" data-status-category="active">查看全部有效</button>
          </div>
        </div>
      `;
      return;
    }

    if ((state.statusCategory === 'inbox' || state.statusCategory === 'active') && closedCount > 0) {
      slot.innerHTML = `
        <div class="empty-state">
          <div class="empty-icon">
            <svg width="22" height="22" viewBox="0 0 24 24" fill="none">
              <path d="M6 7h12l-1 12H7L6 7z" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round"/>
              <path d="M9 7V5a3 3 0 016 0v2" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/>
            </svg>
          </div>
          <div class="empty-title">暂无有效订单</div>
          <div class="empty-desc">当前本地仅有 <strong class="num">${closedCount}</strong> 条已退/取消记录，可切换标签查看。</div>
          <div class="empty-actions">
            <button type="button" class="btn-empty-secondary" data-status-category="closed">查看已退/取消</button>
          </div>
        </div>
      `;
      return;
    }

    if (state.statusCategory === 'received' || state.statusCategory === 'closed') {
      const label = state.statusCategory === 'received' ? '已归档' : '已退/取消';
      slot.innerHTML = `
        <div class="empty-state">
          <div class="empty-title">暂无${label}订单</div>
          <div class="empty-desc">当前分类下没有订单记录。</div>
          <div class="empty-actions">
            <button type="button" class="btn-empty-secondary" data-status-category="inbox">返回待收包裹</button>
          </div>
        </div>
      `;
      return;
    }

    if (isMobileWebMode()) {
      slot.innerHTML = `
        <div class="empty-state">
          <div class="empty-title">桌面端暂无本地订单</div>
          <div class="empty-desc">请在桌面端 BuyTrace 同步订单或导入账单后刷新本页。</div>
        </div>
      `;
      return;
    }

    slot.innerHTML = `
      <div class="empty-state">
        <div class="empty-icon">
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none">
            <path d="M6 7h12l-1 12H7L6 7z" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round"/>
            <path d="M9 7V5a3 3 0 016 0v2" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/>
          </svg>
        </div>
        <div class="empty-title">还没有本地订单记录</div>
        <div class="empty-desc">
          点击右上角「同步」按钮扫码登录并同步订单，或在「⋯」中导入淘宝/京东/拼多多账单 CSV；也可以先加载示例数据体验秒搜效果。
        </div>
        <div class="empty-actions">
          <button type="button" class="btn-empty-primary" data-action="seed-demo">加载示例数据预览界面</button>
          <button type="button" class="btn-empty-secondary" data-action="import-file">导入账单 / CSV</button>
        </div>
      </div>
    `;
    return;
  }

  const cardsHtml = state.items.map((item) => renderOrderCard(item, state.query)).join('');
  slot.innerHTML = `
    <div class="order-list" id="order-list" data-cols="${state.gridCols}">${cardsHtml}</div>
    ${buildLoadMoreHtml()}
  `;
}

function appendOrderCards(newItems) {
  const listEl = document.getElementById('order-list');
  const wrapEl = document.getElementById('load-more-wrap');
  if (!listEl) {
    renderOrdersSlot();
    return;
  }
  if (newItems.length > 0) {
    const html = newItems.map((item) => renderOrderCard(item, state.query)).join('');
    listEl.insertAdjacentHTML('beforeend', html);
  }
  if (wrapEl) {
    wrapEl.outerHTML = buildLoadMoreHtml();
  }
}

function renderMobileModal() {
  const modal = document.getElementById('mobile-modal');
  if (!modal) return;

  modal.hidden = !state.mobileModalOpen;
  if (!state.mobileModalOpen) {
    modal.innerHTML = '';
    return;
  }

  const info = state.mobileServerInfo || { running: false, url: '', token: '' };
  const running = Boolean(info.running && info.url);

  modal.innerHTML = `
    <div class="modal-card" role="dialog" aria-modal="true" aria-labelledby="mobile-modal-title">
      <div class="modal-header">
        <span class="modal-title" id="mobile-modal-title">局域网手机端访问</span>
        <button type="button" class="modal-close" data-action="close-mobile-modal" aria-label="关闭">×</button>
      </div>
      <div class="modal-body">
        <div class="modal-desc">
          同一 Wi-Fi 下，手机浏览器扫码或打开下方链接即可只读搜索全部本地订单（链接含随机访问令牌，关闭应用或停止服务后立即失效）。
        </div>
        ${
          running
            ? `
              <div class="qr-box">
                <div class="qr-frame">${renderQrSvg(info.url, 176)}</div>
                <div class="lan-url-row">
                  <input type="text" class="lan-url-input" value="${escapeHtml(info.url)}" readonly />
                  <button type="button" class="btn-copy-url" data-action="copy-mobile-url">复制链接</button>
                </div>
              </div>
              <div class="modal-actions">
                <button type="button" class="btn-modal-danger" data-action="stop-mobile-server">停止服务</button>
              </div>
            `
            : `
              <div class="modal-actions">
                <button type="button" class="btn-modal-primary" data-action="start-mobile-server">开启局域网服务</button>
              </div>
            `
        }
      </div>
    </div>
  `;
}

// ---------- Data Loading ----------
async function refreshDashboard() {
  try {
    const [stats, accounts, addrs] = await Promise.all([
      api.getDashboardStats(),
      api.getAccountStatuses(),
      api.getAddressGroups().catch(() => [])
    ]);
    if (stats) {
      state.stats = stats;
      if (Array.isArray(stats.addresses) && stats.addresses.length > 0) {
        state.addresses = stats.addresses;
      }
    }
    if (Array.isArray(addrs) && addrs.length > 0) {
      state.addresses = addrs;
    } else if (Array.isArray(stats?.addresses)) {
      state.addresses = stats.addresses;
    }
    if (Array.isArray(accounts)) state.accounts = accounts;
    state.mobileError = null;
    renderHeaderActions();
    renderStatusTabs();
    renderFacetPills();
    renderStatsSlot();
  } catch (err) {
    if (isMobileWebMode() && (err?.status === 401 || err?.isNetworkError)) {
      state.mobileError = err.message || '连接失败';
      renderOrdersSlot();
      return;
    }
    showToast(`刷新统计失败: ${err?.message || err}`, 'error');
  }
}

async function fetchOrders({ append = false } = {}) {
  const seq = ++searchSeq;
  if (append) {
    state.loadingMore = true;
    const loadBtn = document.querySelector('[data-action="load-more"]');
    if (loadBtn) {
      loadBtn.disabled = true;
      loadBtn.textContent = '加载中...';
    }
  } else {
    state.loading = true;
  }

  const filter = {
    query: state.query.trim(),
    platform: state.platform,
    statusCategory: getEffectiveStatusCategory(),
    addressFp: state.addressFp,
    startDate: state.startDate,
    endDate: state.endDate,
    sortBy: state.sortBy,
    limit: PAGE_SIZE,
    offset: append ? state.items.length : 0
  };

  let appendedItems = null;

  try {
    const res = await api.searchOrders(filter);
    if (seq !== searchSeq) return;

    state.mobileError = null;
    const newItems = Array.isArray(res?.items) ? res.items : [];
    if (append) {
      state.items = [...state.items, ...newItems];
      appendedItems = newItems;
    } else {
      state.items = newItems;
    }
    state.total = Number(res?.total) || 0;
    state.relaxedTotal = Number(res?.relaxedTotal) || 0;
    state.queryMs = Number(res?.queryMs) || 0;
    if (res?.stats) {
      state.filteredStats = res.stats;
      const selectedMonth = getSelectedChartMonth(state.startDate, state.endDate);
      const returnedMonthly = Array.isArray(res.stats.monthly) ? res.stats.monthly : [];
      if (!selectedMonth || returnedMonthly.length > 1) {
        state.chartMonthlySeries = returnedMonthly;
        state.chartMonthlySeriesKey = getChartContextKey();
      }
      if (Array.isArray(res.stats.addresses) && res.stats.addresses.length > 0 && state.addresses.length === 0) {
        state.addresses = res.stats.addresses;
      }
    }
  } catch (err) {
    if (seq !== searchSeq) return;
    if (isMobileWebMode() && (err?.status === 401 || err?.isNetworkError)) {
      state.mobileError = err.message || '连接失败';
    } else {
      showToast(`查询订单失败: ${err?.message || err}`, 'error');
    }
  } finally {
    if (seq === searchSeq) {
      state.loading = false;
      state.loadingMore = false;
      renderStatusTabs();
      renderFacetPills();
      renderStatsSlot();
      renderSearchMeta();
      if (append && appendedItems !== null) {
        appendOrderCards(appendedItems);
      } else {
        renderOrdersSlot();
      }
    }
  }
}

async function loadSystemInfo() {
  try {
    const info = await api.getSystemInfo();
    if (info) {
      state.systemInfo = info;
      renderHeaderActions();
    }
  } catch {
    // Non-fatal
  }
}

function resetFilters() {
  state.query = '';
  state.platform = '';
  state.statusCategory = 'inbox';
  state.inboxSubFilter = '';
  state.addressFp = '';
  state.timePreset = 'all';
  state.startDate = '';
  state.endDate = '';
  state.sortBy = 'time_desc';
  state.activePopover = null;
  state.editingAddressFp = null;

  const input = document.getElementById('search-input');
  if (input) input.value = '';

  renderHeaderActions();
  renderStatusTabs();
  renderFacetPills();
  renderSearchMeta();
  fetchOrders({ append: false });
}

function resetFacetsOnly() {
  state.platform = '';
  state.inboxSubFilter = '';
  state.addressFp = '';
  state.timePreset = 'all';
  state.startDate = '';
  state.endDate = '';
  state.sortBy = 'time_desc';
  if (state.statusCategory === '') {
    state.statusCategory = 'inbox';
  }
  state.editingAddressFp = null;

  renderStatusTabs();
  renderFacetPills();
  renderSearchMeta();
  fetchOrders({ append: false });
}

function relaxFiltersKeepingQuery() {
  state.platform = '';
  state.statusCategory = '';
  state.inboxSubFilter = '';
  state.addressFp = '';
  state.timePreset = 'all';
  state.startDate = '';
  state.endDate = '';
  state.activePopover = null;

  renderStatusTabs();
  renderFacetPills();
  renderSearchMeta();
  fetchOrders({ append: false });
}

async function markOrderReceivedFlow(id, received) {
  if (!Number.isFinite(id)) return;
  if (!isWailsAvailable()) {
    try {
      await api.markOrderReceived(id, received);
    } catch (err) {
      showToast(`${received ? '归档' : '撤销'}失败: ${err?.message || err}`, 'error');
    }
    return;
  }

  if (state.hoveredCardId === String(id)) {
    state.hoveredCardId = null;
  }

  const prevScrollY = window.scrollY;
  const effectiveCat = getEffectiveStatusCategory();
  const removesFromCurrentList =
    (received &&
      (effectiveCat === 'inbox' ||
        effectiveCat === 'shipping' ||
        effectiveCat === 'arrived' ||
        effectiveCat === 'in_transit' ||
        effectiveCat === 'pending')) ||
    (!received && effectiveCat === 'received');

  const cardEl = document.querySelector(`.order-card[data-id="${CSS.escape(String(id))}"]`);
  if (cardEl && removesFromCurrentList) {
    cardEl.classList.add('is-archiving');
    await new Promise((r) => setTimeout(r, 170));
    state.items = state.items.filter((item) => Number(item.id) !== id);
    state.total = Math.max(0, state.total - 1);
    if (state.items.length > 0) {
      cardEl.remove();
      const wrapEl = document.getElementById('load-more-wrap');
      if (wrapEl) wrapEl.outerHTML = buildLoadMoreHtml();
    } else {
      renderOrdersSlot();
    }
  }

  try {
    await api.markOrderReceived(id, received);
    await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
    if (prevScrollY > 0) {
      requestAnimationFrame(() => window.scrollTo(0, prevScrollY));
    }
    if (received) {
      showToast('已归档到「已归档」', 'success', 5000, {
        label: '撤销',
        onClick: () => {
          markOrderReceivedFlow(id, false);
        }
      });
    } else {
      showToast('已移回「待收包裹」', 'info', 2200);
    }
  } catch (err) {
    if (cardEl) cardEl.classList.remove('is-archiving');
    showToast(`${received ? '标记已收到' : '撤销归档'}失败: ${err?.message || err}`, 'error');
    fetchOrders({ append: false });
  }
}

async function markOrderRefundedFlow(id, refunded) {
  if (!Number.isFinite(id)) return;
  if (!isWailsAvailable()) {
    try {
      await api.markOrderRefunded(id, refunded);
    } catch (err) {
      showToast(`${refunded ? '标记退货退款' : '撤销退货标记'}失败: ${err?.message || err}`, 'error');
    }
    return;
  }

  if (state.hoveredCardId === String(id)) {
    state.hoveredCardId = null;
  }

  const prevScrollY = window.scrollY;
  const effectiveCat = getEffectiveStatusCategory();
  const removesFromCurrentList =
    (refunded && effectiveCat !== '' && effectiveCat !== 'closed') ||
    (!refunded && effectiveCat === 'closed');

  const cardEl = document.querySelector(`.order-card[data-id="${CSS.escape(String(id))}"]`);
  if (cardEl && removesFromCurrentList) {
    cardEl.classList.add('is-archiving');
    await new Promise((r) => setTimeout(r, 170));
    state.items = state.items.filter((item) => Number(item.id) !== id);
    state.total = Math.max(0, state.total - 1);
    if (state.items.length > 0) {
      cardEl.remove();
      const wrapEl = document.getElementById('load-more-wrap');
      if (wrapEl) wrapEl.outerHTML = buildLoadMoreHtml();
    } else {
      renderOrdersSlot();
    }
  }

  try {
    await api.markOrderRefunded(id, refunded);
    await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
    if (prevScrollY > 0) {
      requestAnimationFrame(() => window.scrollTo(0, prevScrollY));
    }
    if (refunded) {
      showToast('已标记退货退款（实付已划杠并移入「已退/取消」）', 'info', 5000, {
        label: '撤销',
        onClick: () => {
          markOrderRefundedFlow(id, false);
        }
      });
    } else {
      showToast('已恢复订单状态', 'success', 2200);
    }
  } catch (err) {
    if (cardEl) cardEl.classList.remove('is-archiving');
    showToast(`${refunded ? '标记退货退款' : '撤销退货标记'}失败: ${err?.message || err}`, 'error');
    fetchOrders({ append: false });
  }
}

// ---------- Actions ----------
async function handleAction(action, el) {
  switch (action) {
    case 'toggle-popover': {
      const target = el.dataset.popover || null;
      state.activePopover = state.activePopover === target ? null : target;
      state.editingAddressFp = null;
      renderHeaderActions();
      renderFacetPills();
      break;
    }

    case 'close-popover': {
      state.activePopover = null;
      state.editingAddressFp = null;
      renderHeaderActions();
      renderFacetPills();
      break;
    }

    case 'select-inbox-sub': {
      const nextSub = el.dataset.sub || '';
      if (state.inboxSubFilter !== nextSub) {
        state.inboxSubFilter = nextSub;
        renderFacetPills();
        renderSearchMeta();
        fetchOrders({ append: false });
      }
      break;
    }

    case 'reset-facets': {
      resetFacetsOnly();
      break;
    }

    case 'clear-filter': {
      const which = el.dataset.filter;
      if (which === 'inboxSub') state.inboxSubFilter = '';
      else if (which === 'time') {
        state.timePreset = 'all';
        state.startDate = '';
        state.endDate = '';
      } else if (which === 'address') state.addressFp = '';
      else if (which === 'platform') state.platform = '';
      else if (which === 'sort') state.sortBy = 'time_desc';
      else if (which === 'allScope') state.statusCategory = 'inbox';
      renderStatusTabs();
      renderFacetPills();
      renderSearchMeta();
      fetchOrders({ append: false });
      break;
    }

    case 'mark-received': {
      const id = Number(el.dataset.id);
      await markOrderReceivedFlow(id, true);
      break;
    }

    case 'unmark-received': {
      const id = Number(el.dataset.id);
      await markOrderReceivedFlow(id, false);
      break;
    }

    case 'mark-refunded': {
      const id = Number(el.dataset.id);
      await markOrderRefundedFlow(id, true);
      break;
    }

    case 'unmark-refunded': {
      const id = Number(el.dataset.id);
      await markOrderRefundedFlow(id, false);
      break;
    }

    case 'toggle-stats': {
      state.statsExpanded = !state.statsExpanded;
      renderStatsSlot();
      break;
    }

    case 'set-chart-scale': {
      const nextScale = el.dataset.scale;
      if (nextScale === 'balanced' || nextScale === 'linear') {
        state.chartScaleMode = nextScale;
        renderStatsSlot();
      }
      break;
    }

    case 'select-chart-month': {
      const monthStr = el.dataset.month || '';
      const match = monthStr.match(/^(\d{4})-(\d{2})$/);
      if (!match) return;
      const currentSelected = getSelectedChartMonth(state.startDate, state.endDate);
      if (currentSelected === monthStr) {
        state.timePreset = 'all';
        state.startDate = '';
        state.endDate = '';
      } else {
        const year = Number(match[1]);
        const month = Number(match[2]);
        const lastDay = String(new Date(year, month, 0).getDate()).padStart(2, '0');
        state.timePreset = 'custom';
        state.startDate = `${match[1]}-${match[2]}-01`;
        state.endDate = `${match[1]}-${match[2]}-${lastDay}`;
      }
      state.activePopover = null;
      renderFacetPills();
      renderSearchMeta();
      renderStatsSlot();
      fetchOrders({ append: false });
      break;
    }

    case 'toggle-gifts': {
      const itemId = String(el.dataset.id || '');
      if (!itemId) return;
      if (state.expandedGifts.has(itemId)) {
        state.expandedGifts.delete(itemId);
      } else {
        state.expandedGifts.add(itemId);
      }
      const item = state.items.find((x) => String(x.id) === itemId);
      const stripEl = el.closest('.gift-strip');
      if (item && stripEl) {
        stripEl.outerHTML = renderGiftStrip(item, state.query);
      }
      break;
    }

    case 'set-sync-mode': {
      state.syncIncremental = el.dataset.mode === 'incremental';
      renderHeaderActions();
      break;
    }

    case 'set-cols': {
      const n = Number(el.dataset.cols);
      if (n === 1 || n === 2 || n === 3) {
        state.gridCols = n;
        try {
          window.localStorage?.setItem(GRID_COLS_KEY, String(n));
        } catch {}
        const inner = document.getElementById('main-inner');
        if (inner) inner.setAttribute('data-cols', String(n));
        const list = document.getElementById('order-list');
        if (list) list.setAttribute('data-cols', String(n));
        renderFacetPills();
      }
      break;
    }

    case 'login': {
      const platform = el.dataset.platform;
      const meta = getPlatformMeta(platform);
      state.activePopover = null;
      renderHeaderActions();
      syncDoneErrorNotified = false;
      try {
        await api.loginPlatform(platform);
        if (isWailsAvailable()) {
          showToast(`${meta.short} 登录成功，正在自动同步最新订单...`, 'info');
          localSyncInFlight = true;
          syncDoneErrorNotified = false;
          state.isSyncing = true;
          renderHeaderActions();
          try {
            await api.syncPlatform(platform, {
              incremental: true,
              maxPages: getMaxPagesForPlatform(platform, true),
              headless: true
            });
          } finally {
            localSyncInFlight = false;
            state.isSyncing = Array.from(state.syncProgressMap.values()).some((x) => !x.done);
            renderHeaderActions();
            await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
          }
        }
      } catch (err) {
        if (!syncDoneErrorNotified) {
          showToast(`${meta.short} 登录或同步失败: ${err?.message || err}`, 'error');
        }
      }
      break;
    }

    case 'sync-one': {
      const platform = el.dataset.platform;
      const opts = {
        incremental: state.syncIncremental,
        maxPages: getMaxPagesForPlatform(platform, state.syncIncremental),
        headless: true
      };
      state.syncProgressMap.delete(platform);
      localSyncInFlight = true;
      syncDoneErrorNotified = false;
      state.isSyncing = true;
      state.activePopover = null;
      renderHeaderActions();
      try {
        await api.syncPlatform(platform, opts);
      } catch (err) {
        if (!syncDoneErrorNotified) {
          showToast(`同步失败: ${err?.message || err}`, 'error');
        }
      } finally {
        localSyncInFlight = false;
        state.isSyncing = Array.from(state.syncProgressMap.values()).some((x) => !x.done);
        renderHeaderActions();
        if (isWailsAvailable()) {
          await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
        }
      }
      break;
    }

    case 'auth-recover': {
      const platform = el.dataset.platform;
      if (!platform) return;
      const opts = {
        incremental: state.syncIncremental,
        maxPages: getMaxPagesForPlatform(platform, state.syncIncremental),
        headless: false
      };
      localSyncInFlight = true;
      syncDoneErrorNotified = false;
      state.isSyncing = true;
      state.activePopover = null;
      renderHeaderActions();
      try {
        await api.syncPlatform(platform, opts);
      } catch (err) {
        if (!syncDoneErrorNotified) {
          showToast(`验证同步失败: ${err?.message || err}`, 'error');
        }
      } finally {
        localSyncInFlight = false;
        state.isSyncing = Array.from(state.syncProgressMap.values()).some((x) => !x.done);
        renderHeaderActions();
        if (isWailsAvailable()) {
          await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
        }
      }
      break;
    }

    case 'sync-all': {
      const opts = {
        incremental: state.syncIncremental,
        maxPages: state.syncIncremental ? 15 : 100,
        headless: true
      };
      state.syncProgressMap.clear();
      localSyncInFlight = true;
      syncDoneErrorNotified = false;
      state.isSyncing = true;
      state.activePopover = null;
      renderHeaderActions();
      try {
        await api.syncAll(opts);
      } catch (err) {
        if (!syncDoneErrorNotified) {
          showToast(`一键同步提示: ${err?.message || err}`, 'error');
        }
      } finally {
        localSyncInFlight = false;
        state.isSyncing = Array.from(state.syncProgressMap.values()).some((x) => !x.done);
        renderHeaderActions();
        if (isWailsAvailable()) {
          await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
        }
      }
      break;
    }

    case 'cancel-sync': {
      try {
        await api.cancelSync();
        showToast('已请求取消同步', 'info');
      } catch (err) {
        showToast(`取消失败: ${err?.message || err}`, 'error');
      }
      break;
    }

    case 'export-csv': {
      state.activePopover = null;
      renderHeaderActions();
      try {
        const path = await api.exportCSV({
          query: state.query.trim(),
          platform: state.platform,
          statusCategory: getEffectiveStatusCategory(),
          addressFp: state.addressFp,
          startDate: state.startDate,
          endDate: state.endDate,
          sortBy: state.sortBy,
          limit: 0,
          offset: 0
        });
        if (path) {
          showToast(`已导出 CSV: ${path}`, 'success');
        }
      } catch (err) {
        showToast(`导出失败: ${err?.message || err}`, 'error');
      }
      break;
    }

    case 'import-file': {
      state.activePopover = null;
      renderHeaderActions();
      try {
        const count = Number(await api.importFile()) || 0;
        if (count > 0) {
          await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
          showToast(`已导入 ${count} 条账单记录`, 'success');
        }
      } catch (err) {
        showToast(`导入失败: ${err?.message || err}`, 'error');
      }
      break;
    }

    case 'seed-demo': {
      try {
        await api.seedDemoData();
        if (isWailsAvailable()) {
          await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
          showToast('已加载演示订单数据', 'success');
        }
      } catch (err) {
        showToast(`加载演示数据失败: ${err?.message || err}`, 'error');
      }
      break;
    }

    case 'toggle-demo': {
      const hasDemo = Boolean(state.stats?.hasDemoData);
      state.activePopover = null;
      renderHeaderActions();
      if (!hasDemo && (state.stats?.totalOrders || 0) > 0) {
        const ok = window.confirm('当前已有真实订单数据，确定要加载演示数据吗？（可随时一键清除）');
        if (!ok) return;
      }
      try {
        if (hasDemo) {
          await api.clearDemoData();
          if (isWailsAvailable()) showToast('已清除演示数据', 'info');
        } else {
          await api.seedDemoData();
          if (isWailsAvailable()) showToast('已加载演示订单数据', 'success');
        }
        if (isWailsAvailable()) {
          await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
        }
      } catch (err) {
        showToast(`操作失败: ${err?.message || err}`, 'error');
      }
      break;
    }

    case 'select-platform': {
      const nextPlatform = el.dataset.platform || '';
      if (state.platform !== nextPlatform) {
        state.platform = nextPlatform;
        renderFacetPills();
        renderSearchMeta();
        fetchOrders({ append: false });
      }
      break;
    }

    case 'select-address': {
      const nextFp = el.dataset.fp || '';
      state.editingAddressFp = null;
      if (state.addressFp !== nextFp) {
        state.addressFp = nextFp;
        renderFacetPills();
        renderSearchMeta();
        fetchOrders({ append: false });
      } else {
        renderFacetPills();
      }
      break;
    }

    case 'filter-address': {
      const fp = el.dataset.fp || '';
      if (!fp) return;
      state.addressFp = state.addressFp === fp ? '' : fp;
      renderFacetPills();
      renderSearchMeta();
      fetchOrders({ append: false });
      break;
    }

    case 'edit-address-alias': {
      if (isMobileWebMode()) return;
      state.editingAddressFp = el.dataset.fp || null;
      renderFacetPills();
      document.getElementById('alias-input')?.focus();
      break;
    }

    case 'cancel-address-alias': {
      state.editingAddressFp = null;
      renderFacetPills();
      break;
    }

    case 'pick-alias-preset': {
      const input = document.getElementById('alias-input');
      if (input) {
        input.value = el.dataset.alias || '';
        input.focus();
      }
      break;
    }

    case 'save-address-alias': {
      const fp = el.dataset.fp || '';
      const alias = (document.getElementById('alias-input')?.value || '').trim();
      if (!fp) return;
      try {
        await api.setAddressAlias(fp, alias);
        state.editingAddressFp = null;
        if (state.addressFp === fp) {
          if (alias) {
            state.addressFp = `alias:${alias}`;
          } else if (fp.startsWith('alias:')) {
            state.addressFp = '';
          }
        }
        showToast(alias ? `已将地址命名为「${alias}」` : '已清除地址别名', 'success', 1800);
        await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
      } catch (err) {
        showToast(`保存别名失败: ${err?.message || err}`, 'error');
      }
      break;
    }

    case 'apply-custom-dates': {
      const startEl = document.getElementById('start-date');
      const endEl = document.getElementById('end-date');
      state.startDate = startEl?.value || '';
      state.endDate = endEl?.value || '';
      state.timePreset = state.startDate || state.endDate ? 'custom' : 'all';
      renderFacetPills();
      renderSearchMeta();
      fetchOrders({ append: false });
      break;
    }

    case 'select-sort': {
      const nextSort = el.dataset.sort || 'time_desc';
      if (state.sortBy !== nextSort) {
        state.sortBy = nextSort;
        renderFacetPills();
        renderSearchMeta();
        fetchOrders({ append: false });
      }
      break;
    }

    case 'copy-pickup-code': {
      const code = el.dataset.pickupCode || '';
      if (!code) return;
      try {
        await navigator.clipboard.writeText(code);
        showToast(`已复制取件码 ${code}`, 'success', 2000);
      } catch {
        showToast(`取件码: ${code}`, 'info', 2500);
      }
      break;
    }

    case 'copy-order-id': {
      const orderId = el.dataset.orderId || '';
      if (!orderId) return;
      try {
        await navigator.clipboard.writeText(orderId);
        showToast(`已复制订单号 ${orderId}`, 'success', 1800);
      } catch {
        showToast(`订单号: ${orderId}`, 'info', 2500);
      }
      break;
    }

    case 'open-url': {
      const url = el.dataset.url || '';
      if (url) {
        await api.openExternalURL(url);
      }
      break;
    }

    case 'delete-order': {
      const id = Number(el.dataset.id);
      if (!Number.isFinite(id)) return;
      if (!isWailsAvailable()) {
        try {
          await api.deleteOrder(id);
        } catch (err) {
          showToast(`删除失败: ${err?.message || err}`, 'error');
        }
        return;
      }

      const prevScrollY = window.scrollY;
      // Optimistically hide/remove card for instant visual feedback
      state.items = state.items.filter((item) => Number(item.id) !== id);
      state.total = Math.max(0, state.total - 1);
      const cardEl = document.querySelector(`.order-card[data-id="${CSS.escape(String(id))}"]`);
      if (cardEl && state.items.length > 0) {
        cardEl.remove();
        const wrapEl = document.getElementById('load-more-wrap');
        if (wrapEl) wrapEl.outerHTML = buildLoadMoreHtml();
      } else {
        renderOrdersSlot();
      }

      try {
        await api.deleteOrder(id);
        await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
        if (prevScrollY > 0) {
          requestAnimationFrame(() => window.scrollTo(0, prevScrollY));
        }
        showToast('已删除该条订单记录', 'info', 5000, {
          label: '撤销',
          onClick: async () => {
            const restoreScrollY = window.scrollY;
            try {
              await api.restoreOrder(id);
              showToast('已恢复订单记录', 'success', 1800);
              await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
              if (restoreScrollY > 0) {
                requestAnimationFrame(() => window.scrollTo(0, restoreScrollY));
              }
            } catch (restoreErr) {
              showToast(`恢复失败: ${restoreErr?.message || restoreErr}`, 'error');
            }
          }
        });
      } catch (err) {
        showToast(`删除失败: ${err?.message || err}`, 'error');
        fetchOrders({ append: false });
      }
      break;
    }

    case 'load-more': {
      fetchOrders({ append: true });
      break;
    }

    case 'reset-filters': {
      resetFilters();
      break;
    }

    case 'relax-filters': {
      relaxFiltersKeepingQuery();
      break;
    }

    case 'retry-mobile': {
      state.mobileError = null;
      renderOrdersSlot();
      await Promise.all([refreshDashboard(), fetchOrders({ append: false })]);
      break;
    }

    case 'open-mobile-modal': {
      state.activePopover = null;
      renderHeaderActions();
      state.mobileModalOpen = true;
      renderMobileModal();
      try {
        const info = await api.getMobileServerInfo();
        if (info) {
          state.mobileServerInfo = info;
          renderMobileModal();
        }
      } catch {
        // Ignore
      }
      break;
    }

    case 'close-mobile-modal': {
      state.mobileModalOpen = false;
      renderMobileModal();
      break;
    }

    case 'start-mobile-server': {
      try {
        const info = await api.startMobileServer();
        if (info) {
          state.mobileServerInfo = info;
          renderMobileModal();
          if (info.running) {
            showToast('局域网手机端服务已开启', 'success');
          }
        }
      } catch (err) {
        showToast(`开启失败: ${err?.message || err}`, 'error');
      }
      break;
    }

    case 'stop-mobile-server': {
      try {
        await api.stopMobileServer();
        state.mobileServerInfo = { running: false, url: '', token: '' };
        renderMobileModal();
        if (isWailsAvailable()) {
          showToast('局域网手机端服务已停止', 'info');
        }
      } catch (err) {
        showToast(`停止失败: ${err?.message || err}`, 'error');
      }
      break;
    }

    case 'copy-mobile-url': {
      const url = state.mobileServerInfo?.url || '';
      if (!url) return;
      try {
        await navigator.clipboard.writeText(url);
        showToast('已复制手机端访问链接', 'success', 1800);
      } catch {
        showToast(url, 'info', 3000);
      }
      break;
    }
  }
}

// ---------- Events & Init ----------
function bindEvents() {
  const searchInput = document.getElementById('search-input');
  const clearBtn = document.getElementById('clear-search-btn');

  const debouncedSearch = debounce(() => {
    fetchOrders({ append: false });
  }, 150);

  searchInput?.addEventListener('input', (e) => {
    state.query = e.target.value;
    renderSearchMeta();
    renderActiveChips();
    debouncedSearch();
  });

  clearBtn?.addEventListener('click', () => {
    state.query = '';
    if (searchInput) {
      searchInput.value = '';
      searchInput.focus();
    }
    renderSearchMeta();
    renderActiveChips();
    fetchOrders({ append: false });
  });

  document.getElementById('mobile-modal')?.addEventListener('click', (e) => {
    if (e.target.id === 'mobile-modal') {
      state.mobileModalOpen = false;
      renderMobileModal();
    }
  });

  // Close open popovers on outside click
  document.addEventListener('click', (e) => {
    if (state.activePopover && !e.target.closest('.popover-anchor')) {
      state.activePopover = null;
      state.editingAddressFp = null;
      renderHeaderActions();
      renderFacetPills();
    }
  });

  // Global keyboard shortcuts: Cmd+K / Ctrl+K, Escape, and Enter-to-archive hovered parcel
  window.addEventListener('keydown', (e) => {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      searchInput?.focus();
      searchInput?.select();
    } else if (e.key === 'Escape') {
      if (state.mobileModalOpen) {
        state.mobileModalOpen = false;
        renderMobileModal();
        return;
      }
      if (state.activePopover) {
        state.activePopover = null;
        state.editingAddressFp = null;
        renderHeaderActions();
        renderFacetPills();
        return;
      }
      if (document.activeElement === searchInput) {
        if (state.query) {
          state.query = '';
          searchInput.value = '';
          renderSearchMeta();
          renderActiveChips();
          fetchOrders({ append: false });
        } else {
          searchInput.blur();
        }
      }
    } else if (
      e.key === 'Enter' &&
      !e.metaKey &&
      !e.ctrlKey &&
      !e.altKey &&
      !e.shiftKey &&
      !e.isComposing &&
      !state.mobileModalOpen &&
      !state.activePopover &&
      !isMobileWebMode() &&
      state.hoveredCardId
    ) {
      const active = document.activeElement;
      const tag = (active?.tagName || '').toUpperCase();
      const isInteractiveFocus =
        tag === 'INPUT' ||
        tag === 'TEXTAREA' ||
        tag === 'SELECT' ||
        tag === 'BUTTON' ||
        tag === 'A' ||
        active?.isContentEditable ||
        active?.getAttribute?.('role') === 'button';
      if (!isInteractiveFocus) {
        const cardEl = document.querySelector(`.order-card[data-id="${CSS.escape(state.hoveredCardId)}"]`);
        if (cardEl && cardEl.dataset.canReceive === '1') {
          e.preventDefault();
          markOrderReceivedFlow(Number(state.hoveredCardId), true);
        }
      }
    }
  });

  // Delegated click handler
  document.getElementById('app')?.addEventListener('click', (e) => {
    const timeBtn = e.target.closest('[data-time-preset]');
    if (timeBtn) {
      applyTimePreset(timeBtn.dataset.timePreset);
      return;
    }

    const statusBtn = e.target.closest('[data-status-category]');
    if (statusBtn) {
      const nextCat = statusBtn.dataset.statusCategory || '';
      if (state.statusCategory !== nextCat) {
        state.statusCategory = nextCat;
        if (nextCat !== 'inbox') {
          state.inboxSubFilter = '';
        }
        renderStatusTabs();
        renderFacetPills();
        renderSearchMeta();
        fetchOrders({ append: false });
      }
      return;
    }

    const actionEl = e.target.closest('[data-action]');
    if (actionEl) {
      handleAction(actionEl.dataset.action, actionEl);
    }
  });

  // Image error fallback (capture phase since img error doesn't bubble)
  document.getElementById('app')?.addEventListener(
    'error',
    (e) => {
      const img = e.target;
      if (img && img.tagName === 'IMG' && img.dataset.imgFallback) {
        const wrap = img.parentElement;
        if (wrap) {
          wrap.innerHTML = renderThumbFallbackSvg();
        }
      }
    },
    true
  );

  // Enter key submits alias edit input; Enter/Space activates focused chart bar
  document.getElementById('app')?.addEventListener('keydown', (e) => {
    if (e.target?.id === 'alias-input' && e.key === 'Enter') {
      e.preventDefault();
      const saveBtn = document.querySelector('[data-action="save-address-alias"]');
      if (saveBtn) handleAction('save-address-alias', saveBtn);
      return;
    }
    if (e.key === 'Enter' || e.key === ' ') {
      const chartBar = e.target?.closest?.('[data-action="select-chart-month"]');
      if (chartBar) {
        e.preventDefault();
        handleAction('select-chart-month', chartBar);
      }
    }
  });

  // Live hover readout for Monthly Spend Trend Chart + hovered card tracking for Enter-to-archive
  document.getElementById('app')?.addEventListener('mouseover', (e) => {
    const card = e.target?.closest?.('.order-card[data-id]');
    if (card && card.dataset.canReceive === '1') {
      state.hoveredCardId = card.dataset.id;
    }
    const barGroup = e.target?.closest?.('.svg-bar-group[data-readout]');
    if (!barGroup) return;
    const readoutEl = document.getElementById('monthly-chart-readout');
    if (readoutEl) {
      readoutEl.textContent = barGroup.dataset.readout || '';
      readoutEl.classList.add('is-hovering');
    }
  });

  document.getElementById('app')?.addEventListener('mouseout', (e) => {
    const card = e.target?.closest?.('.order-card[data-id]');
    if (card) {
      const nextCard = e.relatedTarget?.closest?.('.order-card[data-id]');
      if (!nextCard || nextCard !== card) {
        if (state.hoveredCardId === card.dataset.id) {
          state.hoveredCardId = nextCard?.dataset?.canReceive === '1' ? nextCard.dataset.id : null;
        }
      }
    }
    const barGroup = e.target?.closest?.('.svg-bar-group[data-readout]');
    if (!barGroup) return;
    const nextGroup = e.relatedTarget?.closest?.('.svg-bar-group[data-readout]');
    if (nextGroup) return;
    const readoutEl = document.getElementById('monthly-chart-readout');
    if (readoutEl) {
      readoutEl.textContent = readoutEl.dataset.defaultText || '';
      readoutEl.classList.remove('is-hovering');
    }
  });

  document.getElementById('app')?.addEventListener('focusin', (e) => {
    const card = e.target?.closest?.('.order-card[data-id]');
    if (card && card.dataset.canReceive === '1') {
      state.hoveredCardId = card.dataset.id;
    }
  });

  document.getElementById('app')?.addEventListener('focusout', (e) => {
    const card = e.target?.closest?.('.order-card[data-id]');
    if (card && state.hoveredCardId === card.dataset.id) {
      const nextCard = e.relatedTarget?.closest?.('.order-card[data-id]');
      if (!nextCard || nextCard !== card) {
        state.hoveredCardId = null;
      }
    }
  });

  // Subscribe to Wails sync:progress events
  api.onSyncProgress((ev) => {
    if (!ev) return;
    const key = ev.platform || 'default';
    state.syncProgressMap.set(key, ev);
    state.isSyncing = localSyncInFlight || Array.from(state.syncProgressMap.values()).some((x) => !x.done);
    renderSyncBanner();
    renderHeaderActions();

    if (ev.done) {
      if (ev.error) {
        syncDoneErrorNotified = true;
        showToast(`同步异常: ${ev.error}`, 'error');
      } else {
        showToast(ev.message || '同步完成', 'success');
      }
      // Avoid duplicate refreshes when initiated locally (the local finally block refreshes once).
      if (!localSyncInFlight) {
        refreshDashboard();
        fetchOrders({ append: false });
      }
      setTimeout(() => {
        if (state.syncProgressMap.get(key) === ev) {
          state.syncProgressMap.delete(key);
          renderSyncBanner();
        }
      }, 4500);
    }
  });
}

async function init() {
  mountShell();
  renderHeaderActions();
  renderStatusTabs();
  renderFacetPills();
  renderSearchMeta();
  renderStatsSlot();
  renderOrdersSlot();
  bindEvents();

  await Promise.all([
    refreshDashboard(),
    fetchOrders({ append: false }),
    loadSystemInfo()
  ]);
}

init();
