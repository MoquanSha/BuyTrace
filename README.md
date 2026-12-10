# BuyTrace · 全平台本地购物记录聚合与极速检索

BuyTrace 是一款纯本地运行的桌面端购物记录聚合与极速检索工具（支持 **淘宝 / 天猫**、**京东**、**拼多多**），帮助你 **秒搜「我在哪买的、花了多少钱、寄到哪了」**。

所有订单数据、浏览器登录态（Chrome 独立 Profile）和商品缩略图缓存均保存在本机用户目录，不依赖任何第三方服务器或云端账号。

---

## 核心特性

- **「待收包裹」收件箱与「已归档」分流**
  - 默认首页聚焦所有进行中包裹，筛选器清晰拆分为互斥三类：**`📦 已到站·待取`**、**`在路上`**、**`待发货·待付`**；近 7 天内由快递自动签收/京东自动标「已完成」且尚未确认的包裹同样留在「已到站·待取」，绝不悄悄埋进归档。
  - 支持点击卡片大号 `✓` 按钮或**悬停直接按 `Enter`** 一键标记已收到并归档（本地持久保存，后续重同步绝不反弹，支持 5 秒撤销）；在 `待收包裹` 页搜索时自动穿透检索全量有效订单。
- **实时取件码一键复制 + 智能预估到达时间**
  - 自动从京东时间线与详情轨迹接口（`pcdetail_traceMultiPackage`）、拼多多实时物流与快递柜接口、淘宝物流节点提取**取件码**（含驿站/丰巢品牌标识）与**家门口/物业送达状态**，卡片醒目展示并支持一键复制。
  - 将笼统的「待收货」自动换算为**「预计今天到 / 预计明天到 / 预计后天到」**等动态相对倒计时，次日自动更新。
- **三平台深度同步与真实消费对账（淘宝 / 天猫、京东、拼多多）**
  - 通过本机 Chrome 独立 Profile 扫码登录，动态匹配本机真实 Chrome 版本并持久化会话 Cookie，大幅减少重复验证。
  - **退货退款自动对账 + 红色划杠 + 一键手动标退**：同步时自动核验京东售后（AFS）及退款明细、淘宝子单退款、拼多多售后记录，已退订单自动加红色删除横杠（`已退实付`）并从净支出剔除、重同步不覆盖；也支持对平台未留记录的订单一键 `↩` 手动标退并随时撤销。
  - **合单定价清晰化、赠品折叠 & ¥0 换货溯源**：多商品订单主显本件金额并附注`（合单实付）`；同单赠品自动收纳进主卡 `赠品 ×N` 折叠条；换货/补发 0 元单自动回挂原订单。
- **跨平台双层地址归一与同名合并**
  - 自动清洗省市后缀与镇/街道前缀差异，不落盘完整门牌号与手机号；把同址不同写法的地址改成相同别名（如「家里」「公司」）即自动合并统计与筛选。
- **毫秒级中英文混合检索 + 交互式月度趋势图**
  - 内置 SQLite FTS5 Trigram 全文索引 + 短词子串回退，万级订单检索 ~1.4 ms；月度消费趋势图支持直接数值标签、月均参考线、大件抗压扁「均衡视图 / 真实比例」切换及点击月份直接筛选。
- **局域网手机端访问 & 100% 本地隐私**
  - 一键启动带 128-bit 随机 Token 的只读局域网 Web 服务（自动避开 VPN 网卡、内置零依赖二维码）；支持 UTF-8 BOM CSV 导出（含防公式注入）、账单导入与本地图片白名单 LRU 缓存。

---

## 架构概览

```text
buytrace/
├── main.go                 # Wails v2 桌面应用入口与静态资源嵌入
├── app.go                  # Go <-> Frontend 绑定方法、同步调度与数据目录管理
├── mobile_server.go        # 局域网只读 HTTP 服务（Token 鉴权 + /api/orders /api/stats /api/addresses /api/img）
├── internal/
│   ├── model/              # 订单模型、统一状态分类、地址指纹计算
│   ├── db/                 # SQLite WAL 存储、FTS5 Trigram 索引、统计聚合与软删除
│   ├── browser/            # 基于 go-rod 的淘宝/京东/拼多多同步与登录态管理
│   ├── imgcache/           # 域名白名单校验与本地 LRU 缩略图缓存
│   └── io/                 # UTF-8 BOM CSV 导出与 CSV/JSON 导入
└── frontend/               # Vite + Vanilla JS 轻量级单页应用
```

---

## 本地构建与运行

### 环境依赖

- Go 1.24+
- Node.js 18+（用于构建前端资源）
- [Wails CLI v2](https://wails.io/)
- 本机已安装 Google Chrome / Chromium（用于平台扫码登录与同步）

### 开发模式

```bash
export PATH="/opt/homebrew/bin:$HOME/.local/go/bin:$HOME/go/bin:$HOME/.local/bin:$PATH"
cd frontend && npm install && npm run build && cd ..
wails dev
```

### 打包桌面应用

```bash
export PATH="/opt/homebrew/bin:$HOME/.local/go/bin:$HOME/go/bin:$HOME/.local/bin:$PATH"
wails build
```

生成的 macOS 应用位于 `build/bin/BuyTrace.app`。

### 运行测试

```bash
go vet ./...
go test -v -race -count=1 ./...
```

---

## 数据与隐私位置

运行期所有个人数据均保存在系统用户目录，不会被提交到代码仓库：

- **SQLite 数据库**：`~/Library/Application Support/BuyTrace/buytrace.db`（macOS）
- **缩略图缓存**：`~/Library/Application Support/BuyTrace/imgcache/`
- **Chrome 登录态**：`~/Library/Application Support/BuyTrace/profiles/`

---

## License

[MIT](./LICENSE) © 2026 MoquanSha
