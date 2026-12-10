import { getMobileToken, isWailsAvailable } from './api.js';

export const PLATFORMS = [
  { id: 'taobao', label: '淘宝 / 天猫', short: '淘宝', color: '#EA580C', bg: '#FFF2EC' },
  { id: 'jd', label: '京东', short: '京东', color: '#DC2626', bg: '#FEF2F2' },
  { id: 'pdd', label: '拼多多', short: '拼多多', color: '#C026D3', bg: '#FDF2F8' }
];

const PLATFORM_MAP = Object.fromEntries(PLATFORMS.map((p) => [p.id, p]));

export function getPlatformMeta(platform) {
  if (PLATFORM_MAP[platform]) return PLATFORM_MAP[platform];
  if (platform === 'imported' || !platform) {
    return {
      id: platform || 'imported',
      label: '其他 / 导入',
      short: '其他/导入',
      color: '#64748B',
      bg: '#F1F5F9'
    };
  }
  return {
    id: platform,
    label: platform,
    short: platform,
    color: '#64748B',
    bg: '#F1F5F9'
  };
}

export function escapeHtml(str) {
  if (str === null || str === undefined) return '';
  return String(str)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

function escapeRegExp(str) {
  return str.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

export function highlightText(text, query) {
  const raw = text === null || text === undefined ? '' : String(text);
  const trimmed = (query || '').trim();
  if (!trimmed) return escapeHtml(raw);

  const terms = [...new Set(trimmed.split(/\s+/).filter(Boolean))]
    .sort((a, b) => b.length - a.length)
    .map(escapeRegExp);

  if (!terms.length) return escapeHtml(raw);
  const regex = new RegExp(`(${terms.join('|')})`, 'gi');

  // Match on raw unescaped text first so HTML entities (&amp;, &#39;, &lt;, &gt;, &quot;) are never corrupted.
  let out = '';
  let lastIndex = 0;
  let match;
  while ((match = regex.exec(raw)) !== null) {
    if (match.index > lastIndex) {
      out += escapeHtml(raw.slice(lastIndex, match.index));
    }
    out += `<mark class="hl">${escapeHtml(match[0])}</mark>`;
    lastIndex = regex.lastIndex;
    if (match[0].length === 0) {
      regex.lastIndex++;
    }
  }
  if (lastIndex < raw.length) {
    out += escapeHtml(raw.slice(lastIndex));
  }
  return out;
}

const currencyFmt = new Intl.NumberFormat('zh-CN', {
  minimumFractionDigits: 2,
  maximumFractionDigits: 2
});

export function formatAmount(val) {
  const num = Number(val);
  if (!Number.isFinite(num)) return '0.00';
  return currencyFmt.format(num);
}

export function formatCompactAmount(val) {
  const num = Number(val);
  if (!Number.isFinite(num)) return '¥0';
  if (num >= 10000) return `¥${(num / 10000).toFixed(2)}w`;
  return `¥${currencyFmt.format(num)}`;
}

export function formatChartAmount(val) {
  const num = Number(val);
  if (!Number.isFinite(num) || num <= 0) return '—';
  if (num >= 100000) return `¥${Math.round(num / 1000)}k`;
  if (num >= 1000) return `¥${(num / 1000).toFixed(1).replace(/\.0$/, '')}k`;
  if (num >= 100) return `¥${Math.round(num)}`;
  return `¥${Number.isInteger(num) ? num : num.toFixed(1).replace(/\.0$/, '')}`;
}

export function formatOrderDate(str) {
  if (!str) return '未知时间';
  // Keep YYYY-MM-DD HH:mm if ISO-like, otherwise return clean slice
  const match = String(str).match(/^(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2})/);
  if (match) return `${match[1]} ${match[2]}`;
  return String(str).slice(0, 16);
}

export function formatShortOrderDate(str) {
  if (!str) return '未知时间';
  const match = String(str).match(/^(\d{4})-(\d{2}-\d{2})[T ](\d{2}:\d{2})/);
  if (match) {
    const thisYear = String(new Date().getFullYear());
    return match[1] === thisYear ? `${match[2]} ${match[3]}` : `${match[1]}-${match[2]} ${match[3]}`;
  }
  const dateOnly = String(str).match(/^(\d{4})-(\d{2}-\d{2})/);
  if (dateOnly) {
    const thisYear = String(new Date().getFullYear());
    return dateOnly[1] === thisYear ? dateOnly[2] : `${dateOnly[1]}-${dateOnly[2]}`;
  }
  return String(str).slice(0, 16);
}

export function formatRelativeTime(str) {
  if (!str) return '从未同步';
  const date = new Date(str);
  if (Number.isNaN(date.getTime())) return String(str).slice(0, 16);
  const diffSec = Math.floor((Date.now() - date.getTime()) / 1000);
  if (diffSec < 60) return '刚刚';
  if (diffSec < 3600) return `${Math.floor(diffSec / 60)}分钟前`;
  if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}小时前`;
  if (diffSec < 86400 * 7) return `${Math.floor(diffSec / 86400)}天前`;
  const m = String(date.getMonth() + 1).padStart(2, '0');
  const d = String(date.getDate()).padStart(2, '0');
  return `${date.getFullYear()}-${m}-${d}`;
}

export function formatBytes(bytes) {
  const n = Number(bytes) || 0;
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(1)} MB`;
}

export function getCachedImageUrl(url) {
  if (!url) return '';
  let src = `/api/img?url=${encodeURIComponent(url)}`;
  if (!isWailsAvailable()) {
    const token = getMobileToken();
    if (token) {
      src += `&token=${encodeURIComponent(token)}`;
    }
  }
  return src;
}

export function debounce(fn, waitMs = 150) {
  let timer = null;
  return (...args) => {
    clearTimeout(timer);
    timer = setTimeout(() => fn(...args), waitMs);
  };
}
