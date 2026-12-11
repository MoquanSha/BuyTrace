// Wails v2 backend bridge + LAN mobile HTTP fallback + graceful browser preview.

const MOBILE_TOKEN_KEY = 'buytrace_mobile_token';

let notifyPreview = null;
let previewWarned = false;

export function setPreviewNotifier(fn) {
  notifyPreview = fn;
}

export function isWailsAvailable() {
  return typeof window !== 'undefined' && Boolean(window.go?.main?.App);
}

export function getMobileToken() {
  if (typeof window === 'undefined') return '';
  try {
    const params = new URLSearchParams(window.location.search || '');
    const fromUrl = params.get('token');
    if (fromUrl) {
      window.sessionStorage?.setItem(MOBILE_TOKEN_KEY, fromUrl);
      return fromUrl;
    }
    return window.sessionStorage?.getItem(MOBILE_TOKEN_KEY) || '';
  } catch {
    return '';
  }
}

export function isMobileWebMode() {
  return !isWailsAvailable() && Boolean(getMobileToken());
}

function warnPreview(actionLabel) {
  if (!notifyPreview) return;
  if (!actionLabel && previewWarned) return;
  previewWarned = true;
  const msg = actionLabel
    ? `浏览器预览模式：未连接桌面端后端，无法执行「${actionLabel}」`
    : '当前为浏览器预览模式，未连接桌面端 Go 后端';
  notifyPreview(msg, 'info');
}

async function fetchMobileApi(path) {
  const token = getMobileToken();
  let res;
  try {
    res = await fetch(path, {
      headers: {
        'X-BuyTrace-Token': token
      }
    });
  } catch (err) {
    const netErr = new Error(err?.message || '网络连接失败');
    netErr.isNetworkError = true;
    throw netErr;
  }
  if (res.status === 401) {
    if (notifyPreview) {
      notifyPreview('访问令牌无效或已过期，请在桌面端重新扫码打开', 'error');
    }
    const authErr = new Error('401 Unauthorized');
    authErr.status = 401;
    throw authErr;
  }
  if (!res.ok) {
    const httpErr = new Error(`HTTP ${res.status}`);
    httpErr.status = res.status;
    throw httpErr;
  }
  return res.json();
}

async function callApp(method, args = [], fallbackValue = null, actionLabel = '') {
  const app = typeof window !== 'undefined' ? window.go?.main?.App : null;
  if (!app || typeof app[method] !== 'function') {
    warnPreview(actionLabel);
    return fallbackValue;
  }
  return app[method](...args);
}

async function callAppWrite(method, args = [], actionLabel = '') {
  const app = typeof window !== 'undefined' ? window.go?.main?.App : null;
  if (!app || typeof app[method] !== 'function') {
    const label = actionLabel || method;
    const msg = isMobileWebMode()
      ? `手机端为只读模式，无法执行「${label}」`
      : `未连接桌面端后端，无法执行「${label}」`;
    const err = new Error(msg);
    err.isUnsupportedMode = true;
    throw err;
  }
  return app[method](...args);
}

export const api = {
  searchOrders(filter) {
    if (isMobileWebMode()) {
      const qs = new URLSearchParams({
        query: filter?.query || '',
        platform: filter?.platform || '',
        statusCategory: filter?.statusCategory || '',
        addressFp: filter?.addressFp || '',
        startDate: filter?.startDate || '',
        endDate: filter?.endDate || '',
        sortBy: filter?.sortBy || 'time_desc',
        limit: String(filter?.limit ?? 50),
        offset: String(filter?.offset ?? 0)
      });
      if (filter?.skipStats) {
        qs.set('skipStats', 'true');
      }
      return fetchMobileApi(`/api/orders?${qs.toString()}`);
    }
    return callApp(
      'SearchOrders',
      [filter],
      { items: [], total: 0, relaxedTotal: 0, queryMs: 0 },
      ''
    );
  },

  getDashboardStats() {
    if (isMobileWebMode()) {
      return fetchMobileApi('/api/stats');
    }
    return callApp(
      'GetDashboardStats',
      [],
      {
        totalOrders: 0,
        totalItems: 0,
        totalAmount: 0,
        hasDemoData: false,
        platforms: [],
        monthly: []
      },
      ''
    );
  },

  getAccountStatuses() {
    if (isMobileWebMode()) {
      return fetchMobileApi('/api/accounts');
    }
    return callApp(
      'GetAccountStatuses',
      [],
      [
        { platform: 'taobao', hasProfile: false, lastSyncAt: '', lastStatus: '', lastMessage: '', orderCount: 0 },
        { platform: 'jd', hasProfile: false, lastSyncAt: '', lastStatus: '', lastMessage: '', orderCount: 0 },
        { platform: 'pdd', hasProfile: false, lastSyncAt: '', lastStatus: '', lastMessage: '', orderCount: 0 }
      ],
      ''
    );
  },

  loginPlatform(platform) {
    return callAppWrite('LoginPlatform', [platform], '扫码登录');
  },

  syncPlatform(platform, opts) {
    return callAppWrite('SyncPlatform', [platform, opts], '同步订单');
  },

  syncAll(opts) {
    return callAppWrite('SyncAll', [opts], '一键同步全部');
  },

  cancelSync() {
    return callAppWrite('CancelSync', [], '取消同步');
  },

  exportCSV(filter) {
    return callAppWrite('ExportCSV', [filter], '导出 CSV');
  },

  importFile() {
    return callAppWrite('ImportFile', [], '导入账单 / CSV');
  },

  seedDemoData() {
    return callAppWrite('SeedDemoData', [], '加载示例数据');
  },

  clearDemoData() {
    return callAppWrite('ClearDemoData', [], '清除示例数据');
  },

  deleteOrder(id) {
    return callAppWrite('DeleteOrder', [id], '删除订单');
  },

  restoreOrder(id) {
    return callAppWrite('RestoreOrder', [id], '恢复订单');
  },

  markOrderReceived(id, received) {
    return callAppWrite(
      'MarkOrderReceived',
      [id, Boolean(received)],
      received ? '标记已收到' : '撤销归档'
    );
  },

  markOrderRefunded(id, refunded) {
    return callAppWrite(
      'MarkOrderRefunded',
      [id, Boolean(refunded)],
      refunded ? '标记退货退款' : '撤销退货退款'
    );
  },

  setAddressAlias(fp, alias) {
    return callAppWrite('SetAddressAlias', [fp, alias], '设置地址别名');
  },

  getAddressGroups() {
    if (isMobileWebMode()) {
      return fetchMobileApi('/api/addresses');
    }
    return callApp('GetAddressGroups', [], [], '');
  },

  openExternalURL(url) {
    if (!isWailsAvailable()) {
      if (isMobileWebMode() && url) {
        window.open(url, '_blank', 'noopener,noreferrer');
        return Promise.resolve(null);
      }
      warnPreview('打开原页面');
      return Promise.resolve(null);
    }
    return callApp('OpenExternalURL', [url], null, '打开原页面');
  },

  getSystemInfo() {
    if (isMobileWebMode()) {
      return Promise.resolve({ chromeFound: true, chromePath: '', dbPath: '', cacheBytes: 0 });
    }
    return callApp(
      'GetSystemInfo',
      [],
      { chromeFound: true, chromePath: '', dbPath: '', cacheBytes: 0 },
      ''
    );
  },

  startMobileServer() {
    return callAppWrite('StartMobileServer', [], '开启手机端访问');
  },

  stopMobileServer() {
    return callAppWrite('StopMobileServer', [], '停止手机端访问');
  },

  getMobileServerInfo() {
    return callApp('GetMobileServerInfo', [], { running: false, url: '', token: '' }, '');
  },

  onSyncProgress(handler) {
    if (typeof window !== 'undefined' && typeof window.runtime?.EventsOn === 'function') {
      return window.runtime.EventsOn('sync:progress', handler);
    }
    return () => {};
  }
};
