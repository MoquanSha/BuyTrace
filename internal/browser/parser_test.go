package browser

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/proto"

	"buytrace/internal/model"
)

func almostEqual(a, b float64) bool {
	return math.Abs(a-b) < 0.001
}

func TestParseTaobaoJSON(t *testing.T) {
	fixture := `{
		"mainOrders": [
			{
				"id": "2345678901234567890",
				"orderInfo": {
					"id": "2345678901234567890",
					"createTime": "2025-11-11 10:23:45",
					"orderDetailUrl": "//trade.taobao.com/trade/detail/trade_order_detail.htm?biz_order_id=2345678901234567890"
				},
				"seller": {
					"shopName": "罗技官方旗舰店",
					"nick": "logitech_tmall"
				},
				"payInfo": {
					"actualFee": "428.00"
				},
				"statusInfo": {
					"text": "交易成功"
				},
				"subOrders": [
					{
						"itemInfo": {
							"title": "罗技 MX Master 3S 无线静音鼠标",
							"pic": "//img.alicdn.com/imgextra/i1/mouse.jpg",
							"itemUrl": "//detail.tmall.com/item.htm?id=10001",
							"skuText": [
								{"name": "颜色分类", "value": "石墨黑"},
								{"name": "套餐", "value": "官方标配"}
							]
						},
						"priceInfo": {
							"realTotal": "399.00",
							"original": "599.00"
						},
						"quantity": 1
					},
					{
						"itemInfo": {
							"title": "罗技鼠标收纳包防震硬壳",
							"pic": "//img.alicdn.com/imgextra/i2/case.png",
							"itemUrl": "//detail.tmall.com/item.htm?id=10002",
							"skuText": "黑色标准版"
						},
						"priceInfo": {
							"realTotal": "29.00"
						},
						"quantity": "2"
					}
				]
			},
			{
				"id": "2345678901234567891",
				"orderInfo": {
					"createDay": "2025-10-05"
				},
				"seller": {
					"nick": "minimal_seller"
				},
				"payInfo": {
					"actualFee": 58.5
				},
				"statusInfo": {
					"text": "买家已付款"
				},
				"subOrders": [
					{
						"itemInfo": {
							"title": "Type-C 100W 编织快充数据线",
							"pic": "https://img.alicdn.com/imgextra/i3/cable.jpg",
							"itemUrl": "//item.taobao.com/item.htm?id=10003"
						},
						"priceInfo": {}
					}
				]
			}
		]
	}`

	items, err := ParseTaobaoJSON([]byte(fixture))
	if err != nil {
		t.Fatalf("ParseTaobaoJSON returned unexpected error: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}

	// Item 0: multi-item order first item
	it0 := items[0]
	if it0.Platform != model.PlatformTaobao {
		t.Errorf("expected platform %q, got %q", model.PlatformTaobao, it0.Platform)
	}
	if it0.OrderID != "2345678901234567890" || it0.ItemIndex != 0 {
		t.Errorf("unexpected order/index: %s / %d", it0.OrderID, it0.ItemIndex)
	}
	if it0.Title != "罗技 MX Master 3S 无线静音鼠标" {
		t.Errorf("unexpected title: %q", it0.Title)
	}
	if it0.SKU != "颜色分类:石墨黑; 套餐:官方标配" {
		t.Errorf("unexpected sku: %q", it0.SKU)
	}
	if it0.ShopName != "罗技官方旗舰店" {
		t.Errorf("unexpected shopName: %q", it0.ShopName)
	}
	if !almostEqual(it0.Price, 399.00) || !almostEqual(it0.TotalAmount, 428.00) {
		t.Errorf("unexpected price/total: %.2f / %.2f", it0.Price, it0.TotalAmount)
	}
	if it0.Quantity != 1 || it0.Status != "交易成功" || it0.OrderTime != "2025-11-11 10:23:45" {
		t.Errorf("unexpected qty/status/time: %d / %q / %q", it0.Quantity, it0.Status, it0.OrderTime)
	}
	if it0.ImageURL != "https://img.alicdn.com/imgextra/i1/mouse.jpg" {
		t.Errorf("protocol-relative image URL not normalized: %q", it0.ImageURL)
	}
	if it0.ItemURL != "https://detail.tmall.com/item.htm?id=10001" {
		t.Errorf("protocol-relative item URL not normalized: %q", it0.ItemURL)
	}
	if it0.OrderURL != "https://trade.taobao.com/trade/detail/trade_order_detail.htm?biz_order_id=2345678901234567890" {
		t.Errorf("protocol-relative order URL not normalized: %q", it0.OrderURL)
	}

	// Item 1: multi-item order second item with string quantity and string skuText (legacy realTotal=29.00 / qty=2 -> unit price 14.50)
	it1 := items[1]
	if it1.OrderID != "2345678901234567890" || it1.ItemIndex != 1 {
		t.Errorf("unexpected order/index: %s / %d", it1.OrderID, it1.ItemIndex)
	}
	if it1.Quantity != 2 || it1.SKU != "黑色标准版" || !almostEqual(it1.Price, 14.50) {
		t.Errorf("unexpected second sub-order fields: qty=%d sku=%q price=%.2f", it1.Quantity, it1.SKU, it1.Price)
	}

	// Item 2: missing optional fields (nick fallback, createDay fallback, missing priceInfo -> totalAmount, missing quantity -> 1, default orderURL)
	it2 := items[2]
	if it2.ShopName != "minimal_seller" {
		t.Errorf("expected nick fallback, got %q", it2.ShopName)
	}
	if it2.OrderTime != "2025-10-05" {
		t.Errorf("expected createDay fallback, got %q", it2.OrderTime)
	}
	if it2.Quantity != 1 || !almostEqual(it2.Price, 58.50) || !almostEqual(it2.TotalAmount, 58.50) {
		t.Errorf("unexpected fallback qty/price/total: %d / %.2f / %.2f", it2.Quantity, it2.Price, it2.TotalAmount)
	}
	if !strings.Contains(it2.OrderURL, "2345678901234567891") {
		t.Errorf("expected generated order URL, got %q", it2.OrderURL)
	}
}

func TestParseTaobaoJSON_JSONPAndErrors(t *testing.T) {
	jsonp := `mtopjsonp1({"data":{"mainOrders":[{"id":"99887766","orderInfo":{"createTime":"2025-12-01 08:00:00"},"seller":{"shopName":"测试店"},"payInfo":{"actualFee":"19.90"},"statusInfo":{"text":"已完成"},"subOrders":[{"itemInfo":{"title":"笔记本","pic":"//img.alicdn.com/a.jpg","itemUrl":"//item.taobao.com/item.htm?id=1"},"priceInfo":{"realTotal":"19.90"},"quantity":1}]}]}})`
	items, err := ParseTaobaoJSON([]byte(jsonp))
	if err != nil {
		t.Fatalf("expected JSONP to parse cleanly, got error: %v", err)
	}
	if len(items) != 1 || items[0].OrderID != "99887766" || !almostEqual(items[0].Price, 19.90) {
		t.Fatalf("unexpected JSONP result: %+v", items)
	}

	if _, err := ParseTaobaoJSON([]byte("")); err == nil {
		t.Error("expected error for empty payload")
	}
	if _, err := ParseTaobaoJSON([]byte("{invalid json")); err == nil {
		t.Error("expected error for invalid json")
	}
}

func TestParseJDHTML(t *testing.T) {
	fixture := `<!DOCTYPE html>
<html>
<body>
<table>
  <tbody id="tb-289012345678">
    <tr class="sep-row"><td colspan="5"></td></tr>
    <tr class="tr-th">
      <td colspan="5">
        <span class="dealtime" title="2025-11-12 09:15:30">2025-11-12 09:15:30</span>
        <span class="number">订单号：<a href="//details.jd.com/normal/item.action?orderid=289012345678">289012345678</a></span>
      </td>
    </tr>
    <tr class="tr-bd">
      <td>
        <div class="goods-item">
          <div class="p-img">
            <a href="//item.jd.com/100012043978.html">
              <img src="//misc.360buyimg.com/lib/img/e/blank.gif" data-lazy-img="//img10.360buyimg.com/n7/jfs/t1/cup.jpg" />
            </a>
          </div>
          <div class="p-msg">
            <div class="p-name">
              <a href="//item.jd.com/100012043978.html" class="a-link">膳魔师不锈钢保温水杯 500ml 黑色</a>
            </div>
          </div>
        </div>
        <div class="goods-number">x2</div>
      </td>
      <td rowspan="2">
        <div class="amount"><span>总额 ¥1,299.50</span></div>
      </td>
      <td rowspan="2">
        <span class="order-status ftx-03">已完成</span>
      </td>
    </tr>
    <tr class="tr-bd">
      <td>
        <div class="goods-item">
          <div class="p-img">
            <a href="//item.jd.com/100012043999.html">
              <img src="//img11.360buyimg.com/n7/jfs/t1/brush.jpg" data-lazy-img="done" />
            </a>
          </div>
          <div class="p-msg">
            <div class="p-name">
              <a href="//item.jd.com/100012043999.html" class="a-link">硅胶长柄杯刷清洁套装</a>
            </div>
          </div>
        </div>
        <div class="goods-number">× 3</div>
      </td>
    </tr>
  </tbody>
  <tbody id="tb-289099999999">
    <tr class="tr-th">
      <td colspan="5">
        <span class="dealtime" title="2025-10-20 20:00:00"></span>
        <span class="order-shop"><a class="shop-txt">Keychron旗舰店</a></span>
      </td>
    </tr>
    <tr class="tr-bd">
      <td>
        <div class="goods-item">
          <div class="p-img">
            <img src="https://img14.360buyimg.com/n7/jfs/t1/kb.jpg" />
          </div>
          <div class="p-msg">
            <div class="p-name">
              <a href="//item.jd.com/100088888.html" class="a-link">Keychron K2 Pro 机械键盘</a>
            </div>
          </div>
        </div>
      </td>
      <td>
        <div class="amount"><span>¥599.00</span></div>
      </td>
      <td>
        <span class="order-status">等待收货</span>
      </td>
    </tr>
  </tbody>
</table>
</body>
</html>`

	items, err := ParseJDHTML(fixture)
	if err != nil {
		t.Fatalf("ParseJDHTML returned unexpected error: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}

	// Order 1, item 0: self-operated default shop, data-lazy-img used over blank.gif
	it0 := items[0]
	if it0.Platform != model.PlatformJD || it0.OrderID != "289012345678" || it0.ItemIndex != 0 {
		t.Errorf("unexpected platform/order/index: %+v", it0)
	}
	if it0.ShopName != "京东自营" {
		t.Errorf("expected default shopName '京东自营', got %q", it0.ShopName)
	}
	if it0.Title != "膳魔师不锈钢保温水杯 500ml 黑色" {
		t.Errorf("unexpected title: %q", it0.Title)
	}
	if it0.ImageURL != "https://img10.360buyimg.com/n7/jfs/t1/cup.jpg" {
		t.Errorf("expected data-lazy-img normalized to https, got %q", it0.ImageURL)
	}
	if it0.ItemURL != "https://item.jd.com/100012043978.html" {
		t.Errorf("unexpected item URL: %q", it0.ItemURL)
	}
	if it0.OrderURL != "https://details.jd.com/normal/item.action?orderid=289012345678" {
		t.Errorf("unexpected order URL: %q", it0.OrderURL)
	}
	if it0.Quantity != 2 || !almostEqual(it0.TotalAmount, 1299.50) || it0.Status != "已完成" || it0.OrderTime != "2025-11-12 09:15:30" {
		t.Errorf("unexpected fields: qty=%d total=%.2f status=%q time=%q", it0.Quantity, it0.TotalAmount, it0.Status, it0.OrderTime)
	}

	// Order 1, item 1: data-lazy-img="done" falls back to src, quantity "× 3" -> 3
	it1 := items[1]
	if it1.OrderID != "289012345678" || it1.ItemIndex != 1 {
		t.Errorf("unexpected second row order/index: %s / %d", it1.OrderID, it1.ItemIndex)
	}
	if it1.ImageURL != "https://img11.360buyimg.com/n7/jfs/t1/brush.jpg" {
		t.Errorf("expected src fallback when data-lazy-img=done, got %q", it1.ImageURL)
	}
	if it1.Quantity != 3 {
		t.Errorf("expected qty 3, got %d", it1.Quantity)
	}

	// Order 2: third-party shop, title attr fallback for dealtime, missing goods-number defaults to 1, single-item price derived from totalAmount
	it2 := items[2]
	if it2.ShopName != "Keychron旗舰店" {
		t.Errorf("expected shop 'Keychron旗舰店', got %q", it2.ShopName)
	}
	if it2.OrderTime != "2025-10-20 20:00:00" {
		t.Errorf("expected title fallback for dealtime, got %q", it2.OrderTime)
	}
	if it2.Quantity != 1 || !almostEqual(it2.Price, 599.00) || !almostEqual(it2.TotalAmount, 599.00) {
		t.Errorf("unexpected qty/price/total: %d / %.2f / %.2f", it2.Quantity, it2.Price, it2.TotalAmount)
	}
	if it2.OrderURL != "https://details.jd.com/normal/item.action?orderid=289099999999" {
		t.Errorf("expected default order URL, got %q", it2.OrderURL)
	}
}

func TestParsePDDJSON(t *testing.T) {
	ts := int64(1731312000) // 2024-11-11 timestamp
	expectedTime := time.Unix(ts, 0).Format("2006-01-02 15:04:05")

	snakeFixture := `{
		"orders": [
			{
				"order_sn": "241111-123456789012345",
				"order_time": 1731312000,
				"order_amount": 12990,
				"order_status_prompt": "交易成功",
				"mall": {
					"mall_name": "百亿补贴品牌直营店"
				},
				"order_goods": [
					{
						"goods_id": 88001122,
						"goods_name": "维达抽纸超韧3层24包整箱装",
						"spec": "3层100抽*24包",
						"goods_price": 4995,
						"goods_number": 2,
						"thumb_url": "//img.pddpic.com/mms-material-img/tissue.jpeg"
					},
					{
						"goods_id": 88001123,
						"goods_name": "心相印湿厕纸80抽家庭装",
						"goods_price": 3000,
						"thumb_url": "https://img.pddpic.com/mms-material-img/wipes.jpeg"
					}
				]
			}
		]
	}`

	items, err := ParsePDDJSON([]byte(snakeFixture))
	if err != nil {
		t.Fatalf("ParsePDDJSON(snake_case) error: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}

	it0 := items[0]
	if it0.Platform != model.PlatformPDD || it0.OrderID != "241111-123456789012345" || it0.ItemIndex != 0 {
		t.Errorf("unexpected platform/order/index: %+v", it0)
	}
	if it0.ShopName != "百亿补贴品牌直营店" || it0.Status != "交易成功" {
		t.Errorf("unexpected shop/status: %q / %q", it0.ShopName, it0.Status)
	}
	if !almostEqual(it0.TotalAmount, 129.90) || !almostEqual(it0.Price, 49.95) {
		t.Errorf("cents-to-yuan conversion failed: total=%.2f price=%.2f", it0.TotalAmount, it0.Price)
	}
	if it0.Quantity != 2 || it0.SKU != "3层100抽*24包" {
		t.Errorf("unexpected qty/sku: %d / %q", it0.Quantity, it0.SKU)
	}
	if it0.OrderTime != expectedTime {
		t.Errorf("expected order time %q, got %q", expectedTime, it0.OrderTime)
	}
	if it0.ImageURL != "https://img.pddpic.com/mms-material-img/tissue.jpeg" {
		t.Errorf("expected https image URL, got %q", it0.ImageURL)
	}
	if it0.ItemURL != "https://mobile.yangkeduo.com/goods.html?goods_id=88001122" {
		t.Errorf("unexpected item URL: %q", it0.ItemURL)
	}
	if it0.OrderURL != "https://mobile.yangkeduo.com/order.html?order_sn=241111-123456789012345" {
		t.Errorf("unexpected order URL: %q", it0.OrderURL)
	}

	// Second item: missing spec & missing goods_number -> qty defaults to 1
	it1 := items[1]
	if it1.ItemIndex != 1 || it1.Quantity != 1 || !almostEqual(it1.Price, 30.00) || it1.SKU != "" {
		t.Errorf("unexpected second item: %+v", it1)
	}

	// camelCase + nested ordersStore (window.rawData shape) + ms timestamp
	camelFixture := `{
		"ordersStore": {
			"orderList": [
				{
					"orderSn": "250101-9988776655",
					"orderTime": 1731312000000,
					"payAmount": 8900,
					"orderStatusPrompt": "待收货",
					"mallName": "数码配件工厂店",
					"orderGoods": [
						{
							"goodsId": "776655",
							"goodsName": "氮化镓 65W 三口充电头",
							"skuSpec": "白色折叠插脚",
							"goodsPrice": 8900,
							"goodsNumber": 1,
							"thumbUrl": "//img.pddpic.com/charger.jpg"
						}
					]
				}
			]
		}
	}`

	camelItems, err := ParsePDDJSON([]byte(camelFixture))
	if err != nil {
		t.Fatalf("ParsePDDJSON(camelCase) error: %v", err)
	}
	if len(camelItems) != 1 {
		t.Fatalf("expected 1 camelCase item, got %d", len(camelItems))
	}
	ci := camelItems[0]
	if ci.OrderID != "250101-9988776655" || ci.ShopName != "数码配件工厂店" || ci.SKU != "白色折叠插脚" {
		t.Errorf("unexpected camelCase fields: %+v", ci)
	}
	if !almostEqual(ci.Price, 89.00) || !almostEqual(ci.TotalAmount, 89.00) || ci.OrderTime != expectedTime {
		t.Errorf("unexpected camelCase price/total/time: %.2f / %.2f / %q", ci.Price, ci.TotalAmount, ci.OrderTime)
	}

	if _, err := ParsePDDJSON([]byte("")); err == nil {
		t.Error("expected error on empty PDD payload")
	}
	if _, err := ParsePDDJSON([]byte("not-json")); err == nil {
		t.Error("expected error on invalid PDD JSON")
	}
}

func TestFindSystemChrome(t *testing.T) {
	// Test env override with a temporary executable file.
	tmpDir := t.TempDir()
	fakeChrome := filepath.Join(tmpDir, "fake-chrome")
	if err := os.WriteFile(fakeChrome, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("failed to create fake chrome: %v", err)
	}
	t.Setenv("BUYTRACE_CHROME_PATH", fakeChrome)

	found, err := FindSystemChrome()
	if err != nil {
		t.Fatalf("expected env-overridden chrome to be found, got err: %v", err)
	}
	if found != fakeChrome {
		t.Errorf("expected %q, got %q", fakeChrome, found)
	}

	// Test real system detection without override (must never download anything).
	t.Setenv("BUYTRACE_CHROME_PATH", "")
	sysPath, sysErr := FindSystemChrome()
	if sysErr != nil {
		if !errors.Is(sysErr, ErrChromeNotFound) {
			t.Errorf("expected ErrChromeNotFound when missing, got %v", sysErr)
		}
	} else {
		info, statErr := os.Stat(sysPath)
		if statErr != nil || info.IsDir() {
			t.Errorf("FindSystemChrome returned invalid path %q: %v", sysPath, statErr)
		}
	}
}

func TestSyncManagerHelpers(t *testing.T) {
	mgr := NewSyncManager("/tmp/buytrace", nil)
	if got := mgr.ProfileDir(model.PlatformTaobao); got != filepath.Join("/tmp/buytrace", "profiles", "taobao") {
		t.Errorf("unexpected profile dir: %q", got)
	}

	mgrProfiles := NewSyncManager("/tmp/buytrace/profiles", nil)
	if got := mgrProfiles.ProfileDir(model.PlatformJD); got != filepath.Join("/tmp/buytrace/profiles", "jd") {
		t.Errorf("unexpected profile dir when base ends with profiles: %q", got)
	}

	// Verify per-platform concurrency guard prevents duplicate concurrent runs.
	_, release, err := mgr.acquire(context.Background(), model.PlatformTaobao)
	if err != nil {
		t.Fatalf("first acquire should succeed: %v", err)
	}
	if _, _, err2 := mgr.acquire(context.Background(), model.PlatformTaobao); err2 == nil {
		t.Error("expected second concurrent acquire on same platform to fail")
	}
	// Different platform should still be allowed concurrently.
	_, releaseJD, errJD := mgr.acquire(context.Background(), model.PlatformJD)
	if errJD != nil {
		t.Errorf("acquire on different platform should succeed: %v", errJD)
	}
	releaseJD()
	release()

	// Verify incremental early-stop helper.
	existing := map[string]bool{"o1": true, "o2": true}
	hasFn := func(platform, orderID string) (bool, error) {
		return existing[orderID], nil
	}
	allExist, err := allOrdersExist(model.PlatformTaobao, []model.OrderItem{
		{OrderID: "o1", ItemIndex: 0},
		{OrderID: "o1", ItemIndex: 1},
		{OrderID: "o2", ItemIndex: 0},
	}, hasFn)
	if err != nil || !allExist {
		t.Errorf("expected allOrdersExist=true, got %v, err=%v", allExist, err)
	}
	allExist2, err := allOrdersExist(model.PlatformTaobao, []model.OrderItem{
		{OrderID: "o1", ItemIndex: 0},
		{OrderID: "o3", ItemIndex: 0},
	}, hasFn)
	if err != nil || allExist2 {
		t.Errorf("expected allOrdersExist=false when new order present, got %v, err=%v", allExist2, err)
	}
}

func TestParseTaobaoUltronV2(t *testing.T) {
	fixture := []byte(`{
		"api": "mtop.taobao.order.queryboughtlistv2",
		"data": {
			"hierarchy": {
				"root": "pcTaoBoughtList",
				"structure": {
					"pcTaoBoughtList": ["contentContainer"],
					"contentContainer": ["orderContainer", "paginationContainer"],
					"orderContainer": ["orderHeader", "shopOrderContainer_5127966073682144349"],
					"shopOrderContainer_5127966073682144349": [
						"shopInfo_5127966073682144349",
						"orderColContainer_5127966073682144349",
						"orderStatus_5127966073682144349"
					],
					"orderColContainer_5127966073682144349": [
						"orderDetailCol_5127966073682144349",
						"orderPaymentCol_5127966073682144349"
					],
					"orderDetailCol_5127966073682144349": ["orderItemGroup_5127966073682144349_1_1"],
					"orderItemGroup_5127966073682144349_1_1": [
						"orderItemInfo_5127966073682144349_1001",
						"orderItemInfo_5127966073682144349_1002"
					]
				}
			},
			"data": {
				"shopInfo_5127966073682144349": {
					"tag": "shopInfo",
					"fields": {
						"orderId": "5127966073682144349",
						"shopName": "绿联数码旗舰店",
						"createTime": "2026-12-01 14:20:00",
						"orderDetailUrl": "//trade.taobao.com/trade/detail/trade_order_detail.htm?biz_order_id=5127966073682144349"
					}
				},
				"orderPayment_5127966073682144349": {
					"tag": "orderPayment",
					"fields": {
						"actualFee": {"prefix": "￥", "value": "89.80"},
						"totalFee": {"prefix": "￥", "value": "99.80"}
					}
				},
				"orderStatus_5127966073682144349": {
					"tag": "orderStatus",
					"fields": {
						"title": "交易成功"
					}
				},
				"orderItemInfo_5127966073682144349_1001": {
					"tag": "orderItemInfo",
					"fields": {
						"item": {
							"itemId": "778899001",
							"title": "绿联Type-C快充数据线 100W",
							"pic": "//img.alicdn.com/imgextra/i1/cable.jpg",
							"itemUrl": "//detail.tmall.com/item.htm?id=778899001",
							"skuText": "颜色:黑色; 长度:2米",
							"quantity": "2",
							"priceInfo": {"actualTotalFee": "49.80"}
						}
					}
				},
				"orderItemInfo_5127966073682144349_1002": {
					"tag": "orderItemInfo",
					"fields": {
						"item": {
							"itemId": "778899002",
							"title": "绿联65W氮化镓充电头",
							"pic": "https://img.alicdn.com/imgextra/i2/charger.jpg",
							"skuInfo": [{"skuKey": "插头", "skuValue": "折叠国标"}],
							"quantity": "1",
							"priceInfo": {"promotion": "40.00"}
						}
					}
				},
				"pagination": {
					"tag": "pagination",
					"fields": {"currentPage": 1, "pageSize": 15, "totalCount": 32}
				}
			}
		}
	}`)

	items, err := ParseTaobaoJSON(fixture)
	if err != nil {
		t.Fatalf("ParseTaobaoJSON ultron error: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 ultron items, got %d", len(items))
	}
	if items[0].OrderID != "5127966073682144349" || items[0].ShopName != "绿联数码旗舰店" || items[0].Title != "绿联Type-C快充数据线 100W" {
		t.Errorf("unexpected first ultron item: %+v", items[0])
	}
	if items[0].ImageURL != "https://img.alicdn.com/imgextra/i1/cable.jpg" || items[0].Quantity != 2 || !almostEqual(items[0].TotalAmount, 89.80) {
		t.Errorf("unexpected amounts/urls on first ultron item: %+v", items[0])
	}
	if items[1].SKU != "插头:折叠国标" || items[1].ItemURL != "https://item.taobao.com/item.htm?id=778899002" || !almostEqual(items[1].Price, 40.00) {
		t.Errorf("unexpected second ultron item: %+v", items[1])
	}

	hasNext, known := parseTaobaoHasNextPage(fixture)
	if !known || !hasNext {
		t.Errorf("expected hasNext=true, known=true; got hasNext=%v known=%v", hasNext, known)
	}
}

func TestParseJDJSON_SPA2026(t *testing.T) {
	fixture := []byte(`{
		"success": true,
		"data": {
			"totalNum": 56,
			"orderList": [
				{
					"orderId": "3678439019186266",
					"dateSubmit": "2026-11-11 22:10:05",
					"itemPayInfo": {"price": 199.0, "totalPrice": 199.0, "shouldPay": 179.5},
					"itemDetail": {"itemUrl": "//details.jd.com/normal/item.action?orderid=3678439019186266"},
					"statusInfo": {"orderStateName": "已完成"},
					"shopInfo": {"shopName": ""},
					"wareList": [
						{
							"name": "罗技 G304 无线游戏鼠标",
							"num": 1,
							"productId": 1000123456,
							"imgPath": "",
							"imgPathPostfix": "jfs/t1/mouse.jpg",
							"wareUrl": "//item.jd.com/1000123456.html"
						}
					]
				},
				{
					"orderId": "9001002003004001",
					"dateSubmit": "2026-12-01 10:00:00",
					"itemPayInfo": {"shouldPay": 88.0},
					"statusInfo": {"orderStateName": "等待收货"},
					"shopInfo": {"shopName": "京东超市"},
					"wareList": [
						{"name": "维达抽纸 24包", "num": 2, "productId": 888999, "imgPath": "https://img14.360buyimg.com/n7/vinda.jpg"}
					]
				}
			],
			"parentOrderList": [
				{
					"orderId": "9999999999999999",
					"itemPayInfo": {"shouldPay": 267.5}
				}
			]
		}
	}`)

	items, totalNum, err := ParseJDJSON(fixture)
	if err != nil {
		t.Fatalf("ParseJDJSON error: %v", err)
	}
	if totalNum != 56 {
		t.Errorf("expected totalNum 56, got %d", totalNum)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 deduplicated JD items, got %d", len(items))
	}
	if items[0].ShopName != "京东自营" || items[0].ImageURL != "https://img10.360buyimg.com/n2/jfs/t1/mouse.jpg" || !almostEqual(items[0].TotalAmount, 179.5) {
		t.Errorf("unexpected first JD SPA item: %+v", items[0])
	}
	if items[1].OrderID != "9001002003004001" || items[1].ShopName != "京东超市" || items[1].Quantity != 2 || !almostEqual(items[1].Price, 44.0) {
		t.Errorf("unexpected second JD SPA item: %+v", items[1])
	}
}

func TestParsePDDJSON_Empty(t *testing.T) {
	items, err := ParsePDDJSON([]byte(`{"server_time":1796804288,"orders":[],"extra_info":{}}`))
	if err != nil {
		t.Fatalf("unexpected error on empty PDD orders: %v", err)
	}
	if len(items) != 0 {
		t.Errorf("expected 0 items, got %d", len(items))
	}
}

func TestParseJDJSON_ConsigneePrivacyAndMultiItemPrice(t *testing.T) {
	fixture := []byte(`{
		"success": true,
		"data": {
			"totalNum": 2,
			"orderList": [
				{
					"orderId": "9001001",
					"dateSubmit": "2026-12-01 12:00:00",
					"itemPayInfo": {"shouldPay": 300.0},
					"statusInfo": {"orderStateName": "已完成"},
					"shopInfo": {"shopName": "京东自营"},
					"consigneeInfo": {
						"customerName": "张三",
						"mobile": "138****5678",
						"address": "北京市朝阳区建国路88号SOHO现代城A座1001室",
						"provinceName": "",
						"cityName": "",
						"countyName": ""
					},
					"wareList": [
						{"name": "商品A", "num": 1, "productId": 101},
						{"name": "商品B", "num": 2, "productId": 102}
					]
				},
				{
					"orderId": "9001002",
					"dateSubmit": "2026-12-02 15:30:00",
					"itemPayInfo": {"shouldPay": 99.0},
					"statusInfo": {"orderStateName": "已完成"},
					"shopInfo": {"shopName": "京东超市"},
					"consigneeInfo": {
						"customerName": "李四",
						"mobile": "139****0000",
						"address": "广东省深圳市南山区科技园南区12栋",
						"provinceName": "广东省",
						"cityName": "深圳市",
						"countyName": "南山区"
					},
					"wareList": [
						{"name": "单品C", "num": 1, "productId": 103}
					]
				}
			]
		}
	}`)

	items, _, err := ParseJDJSON(fixture)
	if err != nil {
		t.Fatalf("ParseJDJSON error: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}

	// Multi-item order must NOT write synthetic averaged Price (Price == 0).
	for i := 0; i < 2; i++ {
		it := items[i]
		if it.Price != 0 {
			t.Errorf("multi-item order item %d expected Price=0, got %.2f", i, it.Price)
		}
		if !almostEqual(it.TotalAmount, 300.0) {
			t.Errorf("multi-item order item %d expected TotalAmount=300, got %.2f", i, it.TotalAmount)
		}
		if it.AddressFP == "" || len(it.AddressFP) != 12 {
			t.Errorf("expected 12-char AddressFP, got %q", it.AddressFP)
		}
		if !strings.HasPrefix(it.AddressRegion, "北京市 · 朝阳区") {
			t.Errorf("expected coarse region prefix %q, got %q", "北京市 · 朝阳区", it.AddressRegion)
		}
		if it.AddressRecipient != "张*" {
			t.Errorf("expected masked recipient %q, got %q", "张*", it.AddressRecipient)
		}
		// Privacy check: no building/room numbers or phone digits must leak into AddressRegion or AddressRecipient.
		for _, secret := range []string{"88号", "SOHO", "1001", "138", "5678"} {
			if strings.Contains(it.AddressRegion, secret) || strings.Contains(it.AddressRecipient, secret) {
				t.Errorf("privacy leak: %q found in region=%q or recipient=%q", secret, it.AddressRegion, it.AddressRecipient)
			}
		}
	}

	// Single-item order still derives Price and uses explicit ProvinceName/CityName/CountyName.
	it2 := items[2]
	if !almostEqual(it2.Price, 99.0) {
		t.Errorf("single-item order expected Price=99.0, got %.2f", it2.Price)
	}
	if !strings.HasPrefix(it2.AddressRegion, "广东省 · 深圳市 · 南山区") {
		t.Errorf("expected region prefix %q, got %q", "广东省 · 深圳市 · 南山区", it2.AddressRegion)
	}
	if it2.AddressRecipient != "李*" {
		t.Errorf("expected masked recipient %q, got %q", "李*", it2.AddressRecipient)
	}
	if it2.AddressFP == items[0].AddressFP {
		t.Errorf("expected distinct AddressFP for different addresses, both got %q", it2.AddressFP)
	}
}

func TestIsTargetClosedError(t *testing.T) {
	closedCases := []error{
		io.EOF,
		io.ErrUnexpectedEOF,
		net.ErrClosed,
		fmt.Errorf("wrapped: %w", io.EOF),
		errors.New("cdp: Target closed"),
		errors.New("No target with given id"),
		errors.New("Session with given id not found"),
		errors.New("websocket: close 1006 (abnormal closure): unexpected EOF"),
		errors.New("browser has been closed"),
	}
	for _, err := range closedCases {
		if !isTargetClosedError(err) {
			t.Errorf("expected isTargetClosedError(%v) = true", err)
		}
	}

	nonClosedCases := []error{
		nil,
		context.DeadlineExceeded,
		context.Canceled,
		fmt.Errorf("timed out: %w", context.DeadlineExceeded),
		errors.New("element not found"),
	}
	for _, err := range nonClosedCases {
		if isTargetClosedError(err) {
			t.Errorf("expected isTargetClosedError(%v) = false", err)
		}
	}
}

func TestParseJDJSON_SameDistrictDistinctAddresses(t *testing.T) {
	fixture := []byte(`{
		"data": {
			"totalNum": 2,
			"orderList": [
				{
					"orderId": "8001",
					"dateSubmit": "2026-12-01 10:00:00",
					"itemPayInfo": {"shouldPay": 50.0},
					"statusInfo": {"orderStateName": "已完成"},
					"consigneeInfo": {"customerName": "张三", "mobile": "138****5678", "address": "上海市浦东新区张江路100号"},
					"wareList": [{"name": "物品1", "num": 1, "productId": 1}]
				},
				{
					"orderId": "8002",
					"dateSubmit": "2026-12-02 10:00:00",
					"itemPayInfo": {"shouldPay": 60.0},
					"statusInfo": {"orderStateName": "已完成"},
					"consigneeInfo": {"customerName": "张三", "mobile": "138****5678", "address": "上海市浦东新区世纪大道88号"},
					"wareList": [{"name": "物品2", "num": 1, "productId": 2}]
				}
			]
		}
	}`)
	items, _, err := ParseJDJSON(fixture)
	if err != nil {
		t.Fatalf("ParseJDJSON error: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	if items[0].AddressFP == "" || items[1].AddressFP == "" || items[0].AddressFP == items[1].AddressFP {
		t.Errorf("expected two distinct non-empty AddressFPs in same district, got %q vs %q", items[0].AddressFP, items[1].AddressFP)
	}
}

func TestParsePDDJSON_AddressBookAndErrors(t *testing.T) {
	// Auth/risk error_code must NOT return empty slice with nil error.
	if _, err := ParsePDDJSON([]byte(`{"error_code":40001,"error_msg":"登录已过期"}`)); !errors.Is(err, ErrPDDAuthRequired) {
		t.Errorf("expected ErrPDDAuthRequired for error_code=40001, got %v", err)
	}

	payload := []byte(`{
		"orders": [
			{
				"order_sn": "261209-111",
				"address_id": "99887766",
				"order_amount": 19900,
				"order_time": 1796800000,
				"order_status_prompt": "待发货",
				"mall": {"mall_name": "苹果授权店"},
				"order_goods": [{"goods_id": "1", "goods_name": "Mac保护壳", "goods_price": 19900, "goods_number": 1}]
			},
			{
				"order_sn": "261209-222",
				"address_id": "55443322",
				"order_amount": 2900,
				"order_time": 1796800100,
				"order_status_prompt": "待分享",
				"mall": {"mall_name": "百货店"},
				"order_goods": [{"goods_id": "2", "goods_name": "数据线", "goods_price": 2900, "goods_number": 1}]
			}
		]
	}`)

	book := map[string]pddAddress{
		"99887766": {
			AddressID: "99887766",
			Province:  "浙江省",
			City:      "杭州市",
			District:  "西湖区",
			Address:   "文三路199号",
			Name:      "王五",
			Mobile:    "137****9999",
		},
	}

	items, err := ParsePDDJSONWithAddresses(payload, book)
	if err != nil {
		t.Fatalf("ParsePDDJSONWithAddresses error: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	if items[0].AddressFP == "" || !strings.Contains(items[0].AddressRegion, "杭州市") || items[0].AddressRecipient != "王*" {
		t.Errorf("unexpected book-enriched PDD item: %+v", items[0])
	}
	if items[1].AddressFP == "" || items[1].AddressRegion != "拼多多地址 #3322" {
		t.Errorf("unexpected address_id fallback PDD item: %+v", items[1])
	}
}

func TestSyncManagerStatusUpdater(t *testing.T) {
	mgr := NewSyncManager("/tmp/buytrace", nil)
	// Unset updater returns 0, nil safely.
	n, err := mgr.updateItemStatus(model.PlatformJD, "123", "456", "退货退款")
	if err != nil || n != 0 {
		t.Fatalf("expected (0, nil) when statusUpdater unset, got (%d, %v)", n, err)
	}

	var gotPlatform, gotOrder, gotHint, gotStatus string
	mgr.SetStatusUpdater(func(platform, orderID, itemHint, status string) (int, error) {
		gotPlatform, gotOrder, gotHint, gotStatus = platform, orderID, itemHint, status
		return 1, nil
	})
	n, err = mgr.updateItemStatus(model.PlatformJD, "9001002003004001", "100000100001", "退货退款")
	if err != nil || n != 1 {
		t.Fatalf("expected (1, nil), got (%d, %v)", n, err)
	}
	if gotPlatform != model.PlatformJD || gotOrder != "9001002003004001" || gotHint != "100000100001" || gotStatus != "退货退款" {
		t.Errorf("unexpected callback args: %q %q %q %q", gotPlatform, gotOrder, gotHint, gotStatus)
	}
}

func TestParsePDDJSON_SSRYuanStringsVsCents(t *testing.T) {
	// Live SSR window.rawData uses camelCase YUAN strings ("483", "79", "75.05") alongside
	// cent integers (orderAmountCent: 48300, displayAmount: 48300).
	fixture := []byte(`{
		"ordersStore": {
			"orders": [
				{
					"orderSn": "261209-4830001",
					"orderTime": 1796800000,
					"orderAmount": "483",
					"orderAmountCent": 48300,
					"displayAmount": 48300,
					"orderStatusPrompt": "待分享，差2人",
					"mallName": "旗舰店A",
					"orderGoods": [
						{"goodsId": "101", "goodsName": "高端耳机", "goodsPrice": "483", "goodsNumber": 1}
					]
				},
				{
					"orderSn": "261209-7505002",
					"orderTime": 1796800100,
					"orderAmount": "75.05",
					"orderAmountCent": 7505,
					"orderStatusPrompt": "待收货",
					"mallName": "旗舰店B",
					"orderGoods": [
						{"goodsId": "102", "goodsName": "机械键盘键帽", "goodsPrice": "79", "goodsNumber": 1}
					]
				},
				{
					"orderSn": "261209-yuanonly003",
					"orderTime": 1796800200,
					"orderAmount": "483",
					"orderStatusPrompt": "待发货",
					"mallName": "旗舰店C",
					"orderGoods": [
						{"goodsId": "103", "goodsName": "纯字符串元测试", "goodsPrice": "483", "goodsNumber": 1}
					]
				},
				{
					"order_sn": "261209-displaypref004",
					"order_time": 1796800300,
					"order_amount": 1064,
					"display_amount": 1063,
					"order_status_prompt": "交易成功",
					"mall": {"mall_name": "百货店"},
					"order_goods": [
						{"goods_id": 104, "goods_name": "日用品", "goods_price": 1063, "goods_number": 1}
					]
				}
			]
		}
	}`)

	items, err := ParsePDDJSON(fixture)
	if err != nil {
		t.Fatalf("ParsePDDJSON error: %v", err)
	}
	if len(items) != 4 {
		t.Fatalf("expected 4 items, got %d", len(items))
	}
	if !almostEqual(items[0].TotalAmount, 483.00) || !almostEqual(items[0].Price, 483.00) {
		t.Errorf("SSR whole-yuan 483 corrupted: total=%.2f price=%.2f", items[0].TotalAmount, items[0].Price)
	}
	if !almostEqual(items[1].TotalAmount, 75.05) || !almostEqual(items[1].Price, 79.00) {
		t.Errorf("SSR whole-yuan goodsPrice 79 corrupted: total=%.2f price=%.2f", items[1].TotalAmount, items[1].Price)
	}
	if !almostEqual(items[2].TotalAmount, 483.00) || !almostEqual(items[2].Price, 483.00) {
		t.Errorf("SSR yuan-only string 483 corrupted: total=%.2f price=%.2f", items[2].TotalAmount, items[2].Price)
	}
	if !almostEqual(items[3].TotalAmount, 10.63) || !almostEqual(items[3].Price, 10.63) {
		t.Errorf("expected display_amount (10.63) preferred over order_amount (10.64), got total=%.2f price=%.2f", items[3].TotalAmount, items[3].Price)
	}
}

func TestParsePDDJSON_MergedType2DuoDuoMaiCai(t *testing.T) {
	ts1 := int64(1795800000)
	ts2 := int64(1794200000)
	fixture := []byte(fmt.Sprintf(`{
		"orders": [
			{
				"type": 2,
				"order_sn": "MO-02-261128-999",
				"display_amount": 2439,
				"mall": {"id": "0", "mall_name": "多多买菜"},
				"group_order": {"create_at": %d},
				"orders": [
					{
						"order_sn": "261128-child-1",
						"order_status_prompt": "已提货",
						"order_goods": [
							{"goods_id": "501", "goods_name": "鲜鸡蛋 30枚", "goods_price": 1599, "goods_number": 1, "spec": "30枚/盒"}
						]
					},
					{
						"order_sn": "261128-child-2",
						"order_status_prompt": "已提货",
						"order_goods": [
							{"goods_id": "502", "goods_name": "有机青菜 500g", "goods_price": 840, "goods_number": 1}
						]
					}
				]
			},
			{
				"type": 2,
				"displayAmount": 664,
				"mallName": "多多买菜",
				"sortId": "%d999123",
				"orderStatusPrompt": "待评价",
				"orders": [
					{
						"orderSn": "261109-child-only",
						"orderGoods": [
							{"goodsId": "503", "goodsName": "冰糖心苹果 2斤", "goodsPrice": "6.64", "goodsNumber": 1}
						]
					}
				]
			}
		]
	}`, ts1, ts2))

	items, err := ParsePDDJSON(fixture)
	if err != nil {
		t.Fatalf("ParsePDDJSON(type=2) error: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 flattened 多多买菜 items, got %d: %+v", len(items), items)
	}
	expectedTime1 := time.Unix(ts1, 0).Format("2006-01-02 15:04:05")
	expectedTime2 := time.Unix(ts2, 0).Format("2006-01-02 15:04:05")

	if items[0].OrderID != "MO-02-261128-999" || items[0].ItemIndex != 0 || !almostEqual(items[0].TotalAmount, 24.39) || !almostEqual(items[0].Price, 15.99) {
		t.Errorf("unexpected first 多多买菜 item: %+v", items[0])
	}
	if items[0].OrderTime != expectedTime1 || items[0].Status != "已提货" || items[0].ShopName != "多多买菜" {
		t.Errorf("unexpected time/status/shop on first 多多买菜 item: %+v", items[0])
	}
	if items[1].OrderID != "MO-02-261128-999" || items[1].ItemIndex != 1 || !almostEqual(items[1].Price, 8.40) {
		t.Errorf("unexpected second 多多买菜 item: %+v", items[1])
	}
	if items[2].OrderID != "261109-child-only" || items[2].ItemIndex != 0 || !almostEqual(items[2].TotalAmount, 6.64) || !almostEqual(items[2].Price, 6.64) {
		t.Errorf("unexpected SSR camelCase 多多买菜 item: %+v", items[2])
	}
	if items[2].OrderTime != expectedTime2 || items[2].Status != "待评价" {
		t.Errorf("expected sortId timestamp fallback %q and status 待评价, got %q / %q", expectedTime2, items[2].OrderTime, items[2].Status)
	}
}

func TestParsePDDJSON_VirtualAddressZero(t *testing.T) {
	payload := []byte(`{
		"orders": [
			{
				"order_sn": "261101-virtual",
				"address_id": "0",
				"display_amount": 1500,
				"order_time": 1793500000,
				"order_status_prompt": "交易成功",
				"mall": {"mall_name": "话费充值店"},
				"order_goods": [{"goods_id": "901", "goods_name": "手机话费直充", "goods_price": 1500, "goods_number": 1}]
			}
		]
	}`)
	items, err := ParsePDDJSONWithAddresses(payload, nil)
	if err != nil {
		t.Fatalf("ParsePDDJSONWithAddresses error: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	if items[0].AddressFP != "" || items[0].AddressRegion != "" {
		t.Errorf("virtual order address_id=0 must have empty AddressFP/AddressRegion, got fp=%q region=%q", items[0].AddressFP, items[0].AddressRegion)
	}
}

func TestParsePDDComplaintListJSON(t *testing.T) {
	fixture := []byte(`{
		"store": {
			"listDataMap": {
				"all": {
					"list": [
						{
							"orderSn": "261110-111",
							"goodsId": "77001",
							"listItemStatusVo": {"statusText": "退款成功"},
							"listItemAmountVo": {"orderAmount": "483", "refundAmount": "483"}
						},
						{
							"listItemStatusVo": {"statusText": "退款成功"},
							"listItemAmountVo": {"orderAmount": "50.00", "refundAmount": "10.00"},
							"listItemExtraVo": {"navToDetailPageUrl": "complaint_detail.html?order_sn=261110-222&after_sales_id=99"}
						},
						{
							"orderSn": "261110-333",
							"listItemStatusVo": {"statusText": "待用户寄回换货商品"},
							"listItemAmountVo": {"orderAmount": "622", "refundAmount": null}
						}
					]
				}
			}
		}
	}`)
	recs, err := ParsePDDComplaintListJSON(fixture)
	if err != nil {
		t.Fatalf("ParsePDDComplaintListJSON error: %v", err)
	}
	if len(recs) != 3 {
		t.Fatalf("expected 3 complaint records, got %d", len(recs))
	}
	if recs[0].OrderID != "261110-111" || recs[0].GoodsID != "77001" || !almostEqual(recs[0].RefundAmount, 483.00) {
		t.Errorf("unexpected first complaint record: %+v", recs[0])
	}
	if recs[1].OrderID != "261110-222" || !almostEqual(recs[1].OrderAmount, 50.00) || !almostEqual(recs[1].RefundAmount, 10.00) {
		t.Errorf("unexpected second complaint record: %+v", recs[1])
	}
	if recs[2].OrderID != "261110-333" || recs[2].RefundAmount != 0 {
		t.Errorf("expected exchange complaint refundAmount=0, got %+v", recs[2])
	}
}

func TestParseJDJSON_GiftWareAndExplicitZeroShouldPay(t *testing.T) {
	fixture := []byte(`{
		"success": true,
		"data": {
			"totalNum": 2,
			"orderList": [
				{
					"orderId": "370600001",
					"dateSubmit": "2026-12-01 10:00:00",
					"itemPayInfo": {"shouldPay": 103.50, "totalPrice": 115.00, "price": 115.00},
					"statusInfo": {"orderStateName": "已完成"},
					"shopInfo": {"shopName": "京东自营"},
					"wareList": [
						{"name": "主商品蛋白粉", "num": 1, "productId": 1001, "giftWare": false, "wareType": 0},
						{"name": "赠品摇摇杯", "num": 1, "productId": 1002, "giftWare": true, "wareType": 2}
					]
				},
				{
					"orderId": "370600002",
					"dateSubmit": "2026-12-02 10:00:00",
					"itemPayInfo": {"shouldPay": 0, "totalPrice": 199.00, "price": 199.00},
					"statusInfo": {"orderStateName": "已完成"},
					"shopInfo": {"shopName": "京东自营"},
					"wareList": [
						{"name": "京豆全额抵扣商品", "num": 1, "productId": 1003, "giftWare": false, "wareType": 0}
					]
				}
			]
		}
	}`)

	items, _, err := ParseJDJSON(fixture)
	if err != nil {
		t.Fatalf("ParseJDJSON error: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}
	// Paid item gets full 103.50 unit price; bundled free gift stays 0.
	if !almostEqual(items[0].Price, 103.50) || !almostEqual(items[0].TotalAmount, 103.50) {
		t.Errorf("expected paid item price=103.50, got %.2f (total=%.2f)", items[0].Price, items[0].TotalAmount)
	}
	if items[1].Price != 0 {
		t.Errorf("expected giftWare price=0, got %.2f", items[1].Price)
	}
	// Explicit shouldPay: 0 must NOT fall back to totalPrice: 199.00.
	if items[2].TotalAmount != 0 || items[2].Price != 0 {
		t.Errorf("explicit shouldPay=0 overwritten by totalPrice: total=%.2f price=%.2f", items[2].TotalAmount, items[2].Price)
	}
}

func TestParseJDAFSRepairsHTML(t *testing.T) {
	htmlFixture := `<!DOCTYPE html><html><body>
	<table class="tb-void tb-top">
		<thead>
			<tr><th>返修/退换货编号</th><th>订单编号</th><th>商品名称</th><th>申请时间</th><th>状态</th><th>操作</th></tr>
		</thead>
		<tbody>
			<tr>
				<td><a href="/afs/detail.action?afsServiceId=8800112233445566">8800112233445566</a></td>
				<td><a href="//details.jd.com/normal/item.action?orderid=9001002003004001">9001002003004001</a></td>
				<td><a href="//item.jd.com/100000100001.html">某退货商品</a></td>
				<td>2026-12-08 18:00:00</td>
				<td>用户已确认</td>
				<td><a href="/afs/editApply.action?wareId=100000100001&orderId=9001002003004001&afsServiceId=8800112233445566">查看</a></td>
			</tr>
			<tr>
				<td>8800112233445599</td>
				<td>9001002003004009</td>
				<td><a href="//item.jd.com/100000100099.html">取消售后的商品</a></td>
				<td>2026-12-07 10:00:00</td>
				<td>服务单取消</td>
				<td>查看</td>
			</tr>
			<tr>
				<td>8800112233445500</td>
				<td>9001002003004005</td>
				<td><a href="//item.jd.com/100000100055.html">换货商品</a></td>
				<td>2026-12-06 10:00:00</td>
				<td>已完成</td>
				<td>查看</td>
			</tr>
		</tbody>
	</table>
	<div class="pagin"><a class="next" href="/afs/list/allRepairs.action?dateType=1&page=2">下一页</a></div>
	</body></html>`

	recs, hasNext, err := ParseJDAFSRepairsHTML(htmlFixture)
	if err != nil {
		t.Fatalf("ParseJDAFSRepairsHTML error: %v", err)
	}
	if !hasNext {
		t.Error("expected hasNext=true")
	}
	if len(recs) != 2 {
		t.Fatalf("expected 2 non-cancelled AFS records, got %d: %+v", len(recs), recs)
	}
	if recs[0].AFSServiceID != "8800112233445566" || recs[0].OrderID != "9001002003004001" || recs[0].WareID != "100000100001" || recs[0].AFSState != "用户已确认" {
		t.Errorf("unexpected first AFS record: %+v", recs[0])
	}
	if recs[1].OrderID != "9001002003004005" || recs[1].WareID != "100000100055" || recs[1].AFSState != "已完成" {
		t.Errorf("unexpected second AFS record: %+v", recs[1])
	}

	// Disabled next button should yield hasNext=false.
	lastPageHTML := strings.ReplaceAll(htmlFixture, `class="next"`, `class="next next-disabled"`)
	_, hasNextLast, err := ParseJDAFSRepairsHTML(lastPageHTML)
	if err != nil || hasNextLast {
		t.Errorf("expected hasNext=false on disabled next link, got hasNext=%v err=%v", hasNextLast, err)
	}
}

func TestParseJDAFSOpJSON(t *testing.T) {
	raw := []byte(`{
		"100000100001": {"refund": "8800112233445566"},
		"100000100055": {"track": "8800112233445500&PassKey=xyz"},
		"100000100099": {}
	}`)
	ops, err := ParseJDAFSOpJSON(raw)
	if err != nil {
		t.Fatalf("ParseJDAFSOpJSON error: %v", err)
	}
	if ops["100000100001"].Refund != "8800112233445566" {
		t.Errorf("expected refund ID on 100000100001, got %+v", ops["100000100001"])
	}
	if ops["100000100055"].Refund != "" || ops["100000100055"].Track == "" {
		t.Errorf("expected track-only exchange on 100000100055, got %+v", ops["100000100055"])
	}
	if ops["100000100099"].Refund != "" || ops["100000100099"].Track != "" {
		t.Errorf("expected empty entry on 100000100099, got %+v", ops["100000100099"])
	}

	if !ParseJDAFSFinanceNoRefund(`<table class="detail-head"><tr><td>退款状态</td><td>无退款</td></tr></table>`) {
		t.Error("expected ParseJDAFSFinanceNoRefund=true for 无退款")
	}
	if ParseJDAFSFinanceNoRefund(`<table class="detail-head"><tr><td>退款状态</td><td>退款完成 （上门取退）</td></tr></table>`) {
		t.Error("expected ParseJDAFSFinanceNoRefund=false for 退款完成")
	}
}

func TestParseTaobaoUltronV2_SubItemRefundPaginationZeroAndSubTitle(t *testing.T) {
	fixture := []byte(`{
		"api": "mtop.taobao.order.queryboughtlistv2",
		"data": {
			"hierarchy": {
				"root": "pcTaoBoughtList",
				"structure": {
					"orderContainer": [
						"shopOrderContainer_9540",
						"shopOrderContainer_7138",
						"shopOrderContainer_0001"
					],
					"shopOrderContainer_9540": ["orderItemInfo_9540_1", "orderItemInfo_9540_2"],
					"shopOrderContainer_7138": ["orderItemInfo_7138_1"],
					"shopOrderContainer_0001": ["orderItemInfo_0001_1"]
				}
			},
			"data": {
				"shopInfo_9540": {
					"fields": {"orderId": "9540", "shopName": "测试店A", "createTime": "2026-12-08 10:00:00", "tradeTitle": "卖家已发货"}
				},
				"orderPayment_9540": {
					"fields": {"actualFee": {"value": "40.40"}, "totalFee": {"value": "40.40"}}
				},
				"orderItemInfo_9540_1": {
					"fields": {
						"item": {
							"title": "子商品A(已退款)",
							"quantity": "1",
							"refundStatus": "退款成功",
							"priceInfo": {"actualTotalFee": "13.50"}
						},
						"logisticInfo": {"title": "退款成功", "subTitle": "支付宝¥13.50"}
					}
				},
				"orderItemInfo_9540_2": {
					"fields": {
						"item": {
							"title": "子商品B(正常发货)",
							"quantity": "1",
							"priceInfo": {"actualTotalFee": "26.90"}
						},
						"logisticInfo": {"title": "", "subTitle": "快递员13800138000正在派件"}
					}
				},
				"shopInfo_7138": {
					"fields": {"orderId": "7138", "shopName": "测试店B", "createTime": "2026-09-07 10:00:00", "tradeTitle": "交易关闭"}
				},
				"orderStatus_7138": {
					"fields": {"title": "", "subTitle": "支付宝¥431.00"}
				},
				"orderPayment_7138": {
					"fields": {"actualFee": {"value": "431.00"}}
				},
				"orderItemInfo_7138_1": {
					"fields": {
						"item": {
							"title": "极速退款商品",
							"quantity": "1",
							"refundStatus": "退款成功",
							"priceInfo": {"actualTotalFee": "431.00"}
						},
						"logisticInfo": {"title": "极速退款", "subTitle": "支付宝¥431.00"}
					}
				},
				"shopInfo_0001": {
					"fields": {"orderId": "0001", "shopName": "零元单店铺", "createTime": "2026-12-08 11:00:00", "tradeTitle": "交易成功"}
				},
				"orderStatus_0001": {
					"fields": {"title": "", "subTitle": "顺丰快递员张三13900001111已签收"}
				},
				"orderPayment_0001": {
					"fields": {"actualFee": {"value": "￥0.00"}, "totalFee": {"value": "99.00"}}
				},
				"orderItemInfo_0001_1": {
					"fields": {
						"item": {
							"title": "淘礼金0元单",
							"quantity": "1",
							"priceInfo": {"actualTotalFee": "￥0.00", "promotion": "59.00", "original": "99.00"}
						}
					}
				},
				"pagination": {
					"fields": {"currentPage": 1, "hasMore": true, "pageSize": 30, "totalNum": 504}
				}
			}
		}
	}`)

	items, err := ParseTaobaoJSON(fixture)
	if err != nil {
		t.Fatalf("ParseTaobaoJSON error: %v", err)
	}
	if len(items) != 4 {
		t.Fatalf("expected 4 items, got %d", len(items))
	}
	// Order 9540: partial sub-item refund
	if items[0].Status != "退款成功" {
		t.Errorf("expected sub-item 0 status 退款成功, got %q", items[0].Status)
	}
	if items[1].Status != "卖家已发货" {
		t.Errorf("expected sub-item 1 status 卖家已发货, got %q", items[1].Status)
	}
	// Order 7138: specific logisticInfo.title "极速退款" overrides tradeTitle/refundStatus
	if items[2].Status != "极速退款" {
		t.Errorf("expected order 7138 status 极速退款, got %q", items[2].Status)
	}
	// Order 0001: orderStatus.subTitle courier text ignored -> falls back to tradeTitle "交易成功";
	// explicit ￥0.00 actualFee/actualTotalFee preserved (NOT overwritten by totalFee/original).
	if items[3].Status != "交易成功" {
		t.Errorf("expected order 0001 status 交易成功 (no subTitle pollution), got %q", items[3].Status)
	}
	if items[3].TotalAmount != 0 || items[3].Price != 0 {
		t.Errorf("explicit ￥0.00 overwritten: total=%.2f price=%.2f", items[3].TotalAmount, items[3].Price)
	}

	// Pagination: live hasMore=true
	hasNext, known := parseTaobaoHasNextPage(fixture)
	if !known || !hasNext {
		t.Errorf("expected hasMore=true -> (true, true), got (%v, %v)", hasNext, known)
	}
	// Pagination: hasMore=false
	lastPage := []byte(`{"data":{"data":{"shopInfo_1":{"fields":{}},"pagination":{"fields":{"currentPage":17,"hasMore":false,"pageSize":30,"totalNum":504}}}}}`)
	hasNext, known = parseTaobaoHasNextPage(lastPage)
	if !known || hasNext {
		t.Errorf("expected hasMore=false -> (false, true), got (%v, %v)", hasNext, known)
	}
	// Pagination: totalNum without hasMore
	totalNumOnly := []byte(`{"data":{"data":{"shopInfo_1":{"fields":{}},"pagination":{"fields":{"currentPage":1,"pageSize":30,"totalNum":504}}}}}`)
	hasNext, known = parseTaobaoHasNextPage(totalNumOnly)
	if !known || !hasNext {
		t.Errorf("expected totalNum 504 page 1 -> (true, true), got (%v, %v)", hasNext, known)
	}
	totalNumLast := []byte(`{"data":{"data":{"shopInfo_1":{"fields":{}},"pagination":{"fields":{"currentPage":17,"pageSize":30,"totalNum":504}}}}}`)
	hasNext, known = parseTaobaoHasNextPage(totalNumLast)
	if !known || hasNext {
		t.Errorf("expected totalNum 504 page 17 -> (false, true), got (%v, %v)", hasNext, known)
	}
}

func TestSessionPersistenceHelpers(t *testing.T) {
	// 1. Desktop UA normalization strips HeadlessChrome/ without clobbering host Chrome version.
	gotUA := normalizeDesktopUserAgent("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/158.0.0.0 Safari/537.36")
	wantUA := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36"
	if gotUA != wantUA {
		t.Errorf("normalizeDesktopUserAgent = %q, want %q", gotUA, wantUA)
	}
	if normalizeDesktopUserAgent("   ") != "" {
		t.Errorf("expected empty string for whitespace UA")
	}

	// 2. Session cookies on platform domains get promoted to 30-day persistent cookies.
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cookies := []*proto.NetworkCookie{
		{Name: "cookie2", Value: "abc", Domain: ".taobao.com", Path: "/", Session: true, Expires: -1, HTTPOnly: true, Secure: true},
		{Name: "_tb_token_", Value: "tok", Domain: ".taobao.com", Path: "/", Session: true, Expires: 0},
		{Name: "host_sess", Value: "h1", Domain: "buyertrade.taobao.com", Path: "/trade", Session: true, Expires: -1, Secure: true},
		{Name: "sgcookie", Value: "long", Domain: ".taobao.com", Path: "/", Session: false, Expires: proto.TimeSinceEpoch(now.Add(180 * 24 * time.Hour).Unix())},
		{Name: "pt_key", Value: "jd1", Domain: ".jd.com", Path: "/", Session: true, Expires: -1},
		{Name: "PDDAccessToken", Value: "p1", Domain: ".yangkeduo.com", Path: "/", Session: true, Expires: -1},
		{Name: "other_sess", Value: "x", Domain: ".example.com", Path: "/", Session: true, Expires: -1},
	}
	params := buildPersistentSessionCookieParams(cookies, now)
	if len(params) != 5 {
		t.Fatalf("expected 5 promoted session cookies, got %d", len(params))
	}
	wantExp := proto.TimeSinceEpoch(now.Add(30 * 24 * time.Hour).Unix())
	for _, p := range params {
		if p.Expires != wantExp {
			t.Errorf("cookie %s Expires = %v, want %v", p.Name, p.Expires, wantExp)
		}
		if p.Name == "cookie2" && (p.Domain != ".taobao.com" || p.URL != "") {
			t.Errorf("domain cookie should keep Domain=.taobao.com, got Domain=%q URL=%q", p.Domain, p.URL)
		}
		if p.Name == "host_sess" && (p.Domain != "" || p.URL != "https://buyertrade.taobao.com/trade") {
			t.Errorf("host-only cookie should use URL, got Domain=%q URL=%q", p.Domain, p.URL)
		}
	}

	// 3. Login redirect helper triggers only on login/passport URLs, not baxia/punish CAPTCHA.
	if !isTaobaoLoginRedirect("https://login.taobao.com/member/login.jhtml?redirectURL=...") {
		t.Errorf("expected login.taobao.com to match isTaobaoLoginRedirect")
	}
	if isTaobaoLoginRedirect("https://buyertrade.taobao.com/baxia/punish?x5secdata=1") {
		t.Errorf("baxia/punish must NOT match isTaobaoLoginRedirect")
	}
}

func TestParseJDJSON_ExchangeOrderType69(t *testing.T) {
	fixture := `{
		"data": {
			"totalNum": 1,
			"orderList": [
				{
					"orderId": "351955194210",
					"parentId": "3677439018500052",
					"orderType": 69,
					"dateSubmit": "2026-11-12 10:29:02",
					"itemPayInfo": {"shouldPay": "0.00"},
					"statusInfo": {"orderStateName": "已完成"},
					"shopInfo": {"shopName": "波司登官方旗舰店"},
					"wareList": [
						{"name": "波司登26秋新款羽绒服", "num": 1, "productId": "1001"}
					]
				}
			]
		}
	}`
	items, _, err := ParseJDJSON([]byte(fixture))
	if err != nil || len(items) != 1 {
		t.Fatalf("ParseJDJSON orderType=69: items=%+v err=%v", items, err)
	}
	if items[0].ZeroOrderKind != "exchange" || items[0].OriginOrderID != "3677439018500052" {
		t.Errorf("expected exchange linked to 3677439018500052, got kind=%q origin=%q", items[0].ZeroOrderKind, items[0].OriginOrderID)
	}
}

func TestParseJDPhraseInfoJSON(t *testing.T) {
	ref := time.Date(2026, 12, 9, 19, 30, 0, 0, time.Local)
	raw := []byte(`{
		"data": [
			{
				"orderId": "9001002003004002",
				"operationRemark": "您的订单在京东【星河花园收发室丰巢柜2号柜】投递完成，请上门提货",
				"phraseStatus": [{"phraseContent": "取件码884210", "phraseStatus": "待取件"}]
			},
			{
				"orderId": "9001002003004003",
				"operationRemark": "您的订单预计明天送达，请保持电话畅通",
				"phraseStatus": [{"phraseContent": "正在配送", "phraseStatus": "配送中"}]
			},
			{
				"orderId": "9001002003004004",
				"operationRemark": "您的订单已送达至【家门口】。如有疑问您可以联系配送员",
				"phraseStatus": []
			}
		]
	}`)
	m := ParseJDPhraseInfoJSON(raw, ref)
	if len(m) != 3 {
		t.Fatalf("expected 3 entries, got %d: %+v", len(m), m)
	}
	p1 := m["9001002003004002"]
	if p1.PickupCode != "884210" || p1.PickupStation != "丰巢快递柜" {
		t.Errorf("unexpected JD pickup info: %+v", p1)
	}
	p2 := m["9001002003004003"]
	if p2.ETADate != "2026-12-10" || p2.DeliveryHint != "正在配送" {
		t.Errorf("unexpected JD ETA info: %+v", p2)
	}
	p3 := m["9001002003004004"]
	if p3.DeliveryHint != "已送达 · 家门口" {
		t.Errorf("unexpected JD doorstep delivery hint: %+v", p3)
	}
}

func TestParsePDDShippingJSON(t *testing.T) {
	ref := time.Date(2026, 12, 9, 19, 30, 0, 0, time.Local)

	inTransit := []byte(`{
		"shipping": {
			"time_forecast": {
				"order_detail_status_desc": "运输中 承诺后天送达",
				"time_forecast_desc": "承诺后天送达",
				"trace_status_desc": "运输中"
			},
			"traces": [{"info": "快件离开上海分拨中心", "trace_status_tip": "运输中"}]
		}
	}`)
	info1 := ParsePDDShippingJSON(inTransit, ref)
	if info1.ETADate != "2026-12-11" || info1.DeliveryHint != "运输中" || info1.PickupCode != "" {
		t.Errorf("unexpected PDD in-transit shipping info: %+v", info1)
	}

	cabinet := []byte(`{
		"shipping": {
			"cabinet_info": {
				"status": 3,
				"code": "42-3-1089",
				"company_name": "丰巢快递柜"
			},
			"traces": [{"info": "快件已存入丰巢柜，取件码42-3-1089"}]
		}
	}`)
	info2 := ParsePDDShippingJSON(cabinet, ref)
	if info2.PickupCode != "42-3-1089" || info2.PickupStation != "丰巢快递柜" || info2.DeliveryHint != "待取件" {
		t.Errorf("unexpected PDD cabinet shipping info: %+v", info2)
	}
}

func TestParseJDAFSFinanceConfirmedRefund(t *testing.T) {
	refundedHTML := `<div>服务单号：8800112233 退款金额：¥278.99 退款完成</div>`
	if !ParseJDAFSFinanceConfirmedRefund(refundedHTML) {
		t.Errorf("expected 退款完成 HTML to confirm refund")
	}
	if ParseJDAFSFinanceNoRefund(refundedHTML) {
		t.Errorf("expected 退款完成 HTML not to match NoRefund")
	}
	noRefundHTML := `<div>服务单信息 暂时无退款信息</div>`
	if ParseJDAFSFinanceConfirmedRefund(noRefundHTML) {
		t.Errorf("expected 暂时无退款信息 HTML not to confirm refund")
	}
	if !ParseJDAFSFinanceNoRefund(noRefundHTML) {
		t.Errorf("expected 暂时无退款信息 HTML to match NoRefund")
	}
}

func TestParseJDTraceJSON(t *testing.T) {
	ref := time.Date(2026, 12, 9, 21, 0, 0, 0, time.Local)

	signedWithCode := []byte(`{
		"multiPackageTrackInfoList": [{
			"trackGroupInfo": {
				"orderCarriageInfo": {"carrier": "星河花园社区收发室丰巢柜1号柜"},
				"orderTrackShowList": [
					{"StatusName": "待取件", "Content": "您的订单在京东【星河花园社区收发室丰巢柜1号柜】投递完成，请上门提货"},
					{"StatusName": "已签收", "Content": "您的订单已送达", "virtualNumber": "66381920", "virtualNumberText": "取件码"}
				]
			}
		}]
	}`)
	got1 := ParseJDTraceJSON(signedWithCode, ref)
	if got1.PickupCode != "66381920" || got1.PickupStation != "丰巢快递柜" || got1.DeliveryHint != "待取件" {
		t.Errorf("unexpected JD trace pickup info: %+v", got1)
	}

	doorstep := []byte(`{
		"multiPackageTrackInfoList": [{
			"trackGroupInfo": {
				"orderCarriageInfo": {"carrier": "京东快递"},
				"orderTrackShowList": [
					{"StatusName": "派送中", "Content": "您的订单正在派送中"},
					{"StatusName": "已签收", "Content": "您的订单已送达至【家门口】。如有疑问请联系配送员"}
				]
			}
		}]
	}`)
	got2 := ParseJDTraceJSON(doorstep, ref)
	if got2.PickupCode != "" || got2.DeliveryHint != "已送达 · 家门口" {
		t.Errorf("unexpected JD trace doorstep info: %+v", got2)
	}
}
