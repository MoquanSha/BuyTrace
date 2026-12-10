import {
  PLATFORMS,
  escapeHtml,
  formatAmount,
  formatChartAmount,
  getPlatformMeta
} from './utils.js';

function formatMonthTitle(monthStr) {
  const match = String(monthStr || '').match(/^(\d{4})-(\d{2})$/);
  if (!match) return String(monthStr || '');
  return `${match[1]}年${Number(match[2])}月`;
}

export function renderStatsStrip(stats, expandedOrOpts = false, isFiltered = false, options = {}) {
  let expanded = Boolean(expandedOrOpts);
  let filtered = Boolean(isFiltered);
  let statusCategory = 'active';
  let chartScaleMode = 'auto';
  let selectedMonth = '';
  let chartMonthly = null;

  if (expandedOrOpts && typeof expandedOrOpts === 'object') {
    expanded = Boolean(expandedOrOpts.expanded);
    filtered = Boolean(expandedOrOpts.isFiltered);
    statusCategory = expandedOrOpts.statusCategory ?? 'active';
    chartScaleMode = expandedOrOpts.chartScaleMode || 'auto';
    selectedMonth = expandedOrOpts.selectedMonth || '';
    chartMonthly = Array.isArray(expandedOrOpts.chartMonthly) ? expandedOrOpts.chartMonthly : null;
  } else if (typeof options === 'string') {
    statusCategory = options;
  } else if (options && typeof options === 'object') {
    statusCategory = options.statusCategory ?? 'active';
    chartScaleMode = options.chartScaleMode || 'auto';
    selectedMonth = options.selectedMonth || '';
    chartMonthly = Array.isArray(options.chartMonthly) ? options.chartMonthly : null;
  }

  const totalOrders = Number(stats?.totalOrders) || 0;
  const totalItems = Number(stats?.totalItems) || 0;
  const effectiveAmount = Number(stats?.effectiveAmount ?? stats?.totalAmount ?? 0) || 0;
  const closedAmount = Number(stats?.closedAmount) || 0;
  const platforms = Array.isArray(stats?.platforms) ? stats.platforms : [];
  const monthly = Array.isArray(stats?.monthly) ? stats.monthly : [];

  const isClosedView = statusCategory === 'closed' || (effectiveAmount === 0 && closedAmount > 0);
  const amountMetricLabel = isClosedView ? '已退/取消' : '有效实付';

  const platformMap = new Map(platforms.map((p) => [p.platform, p]));
  const knownPlatformIds = new Set(PLATFORMS.map((p) => p.id));
  const extraPlatforms = platforms
    .filter((p) => {
      if (!p?.platform || knownPlatformIds.has(p.platform)) return false;
      const cnt = Number(p.itemCount) || Number(p.orderCount) || 0;
      const amt = Number(p.totalAmount) || Number(p.effectiveAmount) || 0;
      return cnt > 0 || amt > 0;
    })
    .map((p) => getPlatformMeta(p.platform));

  const displayPlatforms = [...PLATFORMS, ...extraPlatforms];

  const getPlatformAmt = (stat) =>
    isClosedView
      ? (Number(stat?.totalAmount) || 0)
      : (Number(stat?.effectiveAmount ?? stat?.totalAmount) || 0);

  const totalPlatformSpend = displayPlatforms.reduce(
    (acc, meta) => acc + getPlatformAmt(platformMap.get(meta.id)),
    0
  );

  const barSegments = displayPlatforms.map((meta) => {
    const stat = platformMap.get(meta.id);
    const amt = getPlatformAmt(stat);
    const pct = totalPlatformSpend > 0 ? (amt / totalPlatformSpend) * 100 : 0;
    if (pct <= 0) return '';
    return `<div class="spend-bar-seg" style="width:${pct.toFixed(2)}%;background:${meta.color}" title="${escapeHtml(meta.short)}: ${amountMetricLabel} ¥${formatAmount(amt)} (${pct.toFixed(1)}%)"></div>`;
  }).join('');

  const inlineLegend = displayPlatforms.map((meta) => {
    const stat = platformMap.get(meta.id);
    const amt = getPlatformAmt(stat);
    const pct = totalPlatformSpend > 0 ? Math.round((amt / totalPlatformSpend) * 100) : 0;
    return `
      <span class="mini-legend-item" title="${escapeHtml(meta.short)}: ${amountMetricLabel} ¥${formatAmount(amt)}">
        <span class="spend-dot" style="background:${meta.color}"></span>
        <span>${escapeHtml(meta.short)}</span>
        <span class="num">${pct}%</span>
      </span>
    `;
  }).join('');

  const defaultScopeMap = {
    inbox: '待收包裹',
    received: '已归档',
    active: '全部有效',
    closed: '已退/取消'
  };
  const defaultScopeLabel = defaultScopeMap[statusCategory] || '有效记录';
  const scopeBadge = filtered
    ? '<span class="stats-scope-badge filtered">当前筛选</span>'
    : `<span class="stats-scope-badge">${defaultScopeLabel}</span>`;

  const countText = totalItems > totalOrders
    ? `共 <strong class="num">${totalOrders}</strong> 笔（<strong class="num">${totalItems}</strong> 件）`
    : `共 <strong class="num">${totalOrders}</strong> 笔`;

  const amountSummaryHtml = isClosedView
    ? `已退/取消总额 <strong class="num stats-closed-total">¥${formatAmount(closedAmount)}</strong>`
    : `有效实付 <strong class="num">¥${formatAmount(effectiveAmount)}</strong>`;

  const closedChip = !isClosedView && closedAmount > 0
    ? `<span class="stats-closed-chip num" title="已退款或已取消订单金额（不计入有效实付）">含已退/取消 ¥${formatAmount(closedAmount)}</span>`
    : '';

  const compactRow = `
    <div class="stats-compact-row">
      <div class="stats-compact-left">
        ${scopeBadge}
        <span class="stats-summary-pill">
          ${countText} · ${amountSummaryHtml}
        </span>
        ${closedChip}
        <div class="spend-bar-inline-wrap" title="${isClosedView ? '平台已退/取消金额占比' : '平台消费占比'}">
          <div class="spend-bar-track compact">
            ${barSegments || '<div class="spend-bar-empty"></div>'}
          </div>
          <div class="mini-legend">${inlineLegend}</div>
        </div>
      </div>
      <button type="button" class="btn-ghost-xs" data-action="toggle-stats">
        ${expanded ? '收起趋势' : '月度趋势'}
        <svg width="12" height="12" viewBox="0 0 16 16" fill="none">
          <path d="${expanded ? 'M4 10l4-4 4 4' : 'M4 6l4 4 4-4'}" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/>
        </svg>
      </button>
    </div>
  `;

  if (!expanded) {
    return `<div class="stats-strip">${compactRow}</div>`;
  }

  const displayMonthly = chartMonthly && chartMonthly.length > 0 ? chartMonthly : monthly;
  const chartBlock = renderMonthlySection(displayMonthly, {
    isClosedView,
    chartScaleMode,
    selectedMonth
  });

  return `
    <div class="stats-strip expanded">
      ${compactRow}
      <div class="stats-monthly-drawer">
        ${chartBlock}
      </div>
    </div>
  `;
}

export { renderStatsStrip as renderStatsSummary };

function renderMonthlySection(monthly, { isClosedView = false, chartScaleMode = 'auto', selectedMonth = '' } = {}) {
  const title = isClosedView ? '月度已退/取消趋势' : '月度消费趋势';

  if (!monthly || monthly.length === 0) {
    return `
      <div class="monthly-chart-header">
        <div class="monthly-chart-header-left">
          <span class="monthly-chart-title">${title}</span>
          <span class="monthly-chart-readout">暂无数据</span>
        </div>
      </div>
      <div class="monthly-chart-wrap">
        <div class="chart-empty">暂无月度消费记录</div>
      </div>
    `;
  }

  const sorted = [...monthly]
    .sort((a, b) => String(a.month).localeCompare(String(b.month)))
    .slice(-12);

  const getMonthVal = (m) =>
    isClosedView
      ? (Number(m.totalAmount) || 0)
      : (Number(m.effectiveAmount ?? m.totalAmount) || 0);

  const vals = sorted.map(getMonthVal);
  const maxVal = Math.max(...vals, 0);
  const nonZero = vals.filter((v) => v > 0).sort((a, b) => a - b);

  let median = 0;
  if (nonZero.length > 0) {
    const mid = Math.floor(nonZero.length / 2);
    median = nonZero.length % 2 === 1
      ? nonZero[mid]
      : (nonZero[mid - 1] + nonZero[mid]) / 2;
  }

  const hasOutlier = nonZero.length >= 2 && median > 0 && maxVal > median * 5;
  const effectiveScale =
    chartScaleMode === 'balanced'
      ? 'balanced'
      : chartScaleMode === 'linear'
        ? 'linear'
        : hasOutlier
          ? 'balanced'
          : 'linear';

  const avgVal = sorted.length > 0
    ? vals.reduce((acc, v) => acc + v, 0) / sorted.length
    : 0;

  const metricLabel = isClosedView ? '已退/取消' : '有效实付';
  const buildBarReadout = (m) => {
    const val = getMonthVal(m);
    const orders = Number(m.orderCount) || 0;
    return `${formatMonthTitle(m.month)} · ${metricLabel} ¥${formatAmount(val)} · ${orders}笔`;
  };

  const selectedEntry = selectedMonth
    ? sorted.find((m) => String(m.month) === selectedMonth)
    : null;

  const defaultReadout = selectedEntry
    ? `已筛选 ${buildBarReadout(selectedEntry)} · 再点取消`
    : `近 ${sorted.length} 个月 · 月均 ¥${formatAmount(avgVal)} · 点击柱子可筛选该月`;

  const svgHtml = renderMonthlySvg(sorted, {
    isClosedView,
    getMonthVal,
    maxVal,
    avgVal,
    effectiveScale,
    selectedMonth,
    buildBarReadout
  });

  return `
    <div class="monthly-chart-header">
      <div class="monthly-chart-header-left">
        <span class="monthly-chart-title">${title}</span>
        <span
          class="monthly-chart-readout num${selectedEntry ? ' is-selected' : ''}"
          id="monthly-chart-readout"
          data-default-text="${escapeHtml(defaultReadout)}"
          data-default-selected="${selectedEntry ? '1' : '0'}"
        >${escapeHtml(defaultReadout)}</span>
      </div>
      <div class="monthly-chart-header-right">
        <div class="chart-scale-toggle" role="group" aria-label="柱高比例模式">
          <button
            type="button"
            class="chart-scale-btn ${effectiveScale === 'balanced' ? 'active' : ''}"
            data-action="set-chart-scale"
            data-scale="balanced"
            title="平方根缩放：避免单月大额支出压缩其余月份（柱顶仍展示真实金额）"
          >均衡视图</button>
          <button
            type="button"
            class="chart-scale-btn ${effectiveScale === 'linear' ? 'active' : ''}"
            data-action="set-chart-scale"
            data-scale="linear"
            title="按真实金额线性比例显示柱高"
          >真实比例</button>
        </div>
      </div>
    </div>
    <div class="monthly-chart-wrap" id="monthly-chart-wrap">
      ${svgHtml}
    </div>
  `;
}

function renderMonthlySvg(sorted, {
  isClosedView = false,
  getMonthVal,
  maxVal,
  avgVal,
  effectiveScale,
  selectedMonth = '',
  buildBarReadout
}) {
  const width = 880;
  const height = 184;
  const padLeft = 14;
  const padRight = 74;
  const padTop = 28;
  const padBottom = 28;
  const chartW = width - padLeft - padRight;
  const chartH = height - padTop - padBottom;
  const baseY = padTop + chartH;

  const scaleRatio = (val) => {
    if (val <= 0 || maxVal <= 0) return 0;
    return effectiveScale === 'balanced' ? Math.sqrt(val / maxVal) : val / maxVal;
  };

  const count = sorted.length;
  const slotW = chartW / count;
  const barW = Math.min(38, Math.max(20, slotW * 0.50));

  const years = new Set(sorted.map((m) => String(m.month || '').slice(0, 4)).filter(Boolean));
  const spansYears = years.size > 1;

  // Average reference line with dedicated right-hand gutter label (zero overlap with bars/labels)
  let avgLineHtml = '';
  if (avgVal > 0 && maxVal > 0) {
    const avgY = Math.max(padTop + 8, Math.min(baseY - 8, baseY - scaleRatio(avgVal) * chartH));
    const avgLabel = `月均 ${formatChartAmount(avgVal)}`;
    avgLineHtml = `
      <g class="svg-avg-group" aria-hidden="true">
        <line x1="${padLeft}" y1="${avgY.toFixed(1)}" x2="${width - padRight + 4}" y2="${avgY.toFixed(1)}" class="svg-avg-line${isClosedView ? ' closed' : ''}" />
        <text x="${width - padRight + 9}" y="${(avgY + 3.5).toFixed(1)}" text-anchor="start" class="svg-avg-label${isClosedView ? ' closed' : ''}">${escapeHtml(avgLabel)}</text>
      </g>
    `;
  }

  const midY = padTop + chartH * 0.5;

  const bars = sorted
    .map((m, idx) => {
      const val = getMonthVal(m);
      const isZero = val <= 0;
      const barH = isZero ? 2 : Math.max(6, scaleRatio(val) * chartH);
      const slotX = padLeft + idx * slotW;
      const x = slotX + (slotW - barW) / 2;
      const y = baseY - barH;
      const centerX = slotX + slotW / 2;
      const monthStr = String(m.month || '');

      let shortLabel = escapeHtml(monthStr);
      if (monthStr.length >= 7) {
        const yy = monthStr.slice(2, 4);
        const mmNum = Number(monthStr.slice(5, 7));
        const mmStr = String(mmNum).padStart(2, '0');
        shortLabel = spansYears && (idx === 0 || mmNum === 1) ? `${yy}/${mmStr}` : `${mmNum}月`;
      }

      const isPeak = maxVal > 0 && val === maxVal;
      const isSelected = Boolean(selectedMonth && monthStr === selectedMonth);
      const valLabel = formatChartAmount(val);
      const valY = Math.max(15, y - 7);
      const readoutText = buildBarReadout(m);

      const groupClasses = [
        'svg-bar-group',
        isClosedView ? 'is-closed' : '',
        isPeak ? 'is-peak' : '',
        isSelected ? 'is-selected' : '',
        isZero ? 'is-zero' : ''
      ].filter(Boolean).join(' ');

      const barClasses = [
        'svg-bar',
        isClosedView ? 'closed' : '',
        isPeak ? 'peak' : '',
        isSelected ? 'selected' : '',
        isZero ? 'zero' : ''
      ].filter(Boolean).join(' ');

      const colBgX = slotX + Math.max(2, (slotW - barW) / 2 - 7);
      const colBgW = Math.min(slotW - 4, barW + 14);

      return `
        <g
          class="${groupClasses}"
          data-action="select-chart-month"
          data-month="${escapeHtml(monthStr)}"
          data-readout="${escapeHtml(readoutText)}"
          role="button"
          tabindex="0"
          aria-label="${escapeHtml(readoutText)}"
          aria-pressed="${isSelected ? 'true' : 'false'}"
        >
          <rect
            x="${colBgX.toFixed(1)}"
            y="${(padTop - 18).toFixed(1)}"
            width="${colBgW.toFixed(1)}"
            height="${(height - padTop + 14).toFixed(1)}"
            rx="6"
            class="svg-col-highlight"
          />
          <rect
            x="${x.toFixed(1)}"
            y="${y.toFixed(1)}"
            width="${barW.toFixed(1)}"
            height="${barH.toFixed(1)}"
            rx="${isZero ? '1' : '4'}"
            class="${barClasses}"
          />
          <text
            x="${centerX.toFixed(1)}"
            y="${valY.toFixed(1)}"
            text-anchor="middle"
            class="svg-val-label${isZero ? ' zero' : ''}${isPeak ? ' peak' : ''}${isSelected ? ' selected' : ''}"
          >${escapeHtml(valLabel)}</text>
          <text
            x="${centerX.toFixed(1)}"
            y="${height - 9}"
            text-anchor="middle"
            class="svg-axis-label${isSelected ? ' selected' : ''}${isPeak ? ' peak' : ''}"
          >${shortLabel}</text>
          <rect
            x="${slotX.toFixed(1)}"
            y="0"
            width="${slotW.toFixed(1)}"
            height="${height}"
            fill="transparent"
            class="svg-hit-area"
          />
        </g>
      `;
    })
    .join('');

  return `
    <svg viewBox="0 0 ${width} ${height}" class="monthly-svg" role="img" aria-label="${isClosedView ? '月度已退/取消趋势图' : '月度消费趋势图'}">
      <line x1="${padLeft}" y1="${midY.toFixed(1)}" x2="${width - padRight + 4}" y2="${midY.toFixed(1)}" stroke="#F3F4F6" stroke-width="1" />
      <line x1="${padLeft}" y1="${baseY.toFixed(1)}" x2="${width - padRight + 4}" y2="${baseY.toFixed(1)}" stroke="#E5E7EB" stroke-width="1" />
      ${bars}
      ${avgLineHtml}
    </svg>
  `;
}
