package io

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"buytrace/internal/model"
)

func TestExportAndImportCSVRoundTrip(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "exports", "orders.csv")
	want := []model.OrderItem{
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "TB-9001",
			ItemIndex:   0,
			Title:       `膳魔师"保温"水杯, 500ml`,
			SKU:         "星空灰 / 500ml",
			ShopName:    "膳魔师官方旗舰店",
			Price:       189.50,
			TotalAmount: 189.50,
			Quantity:    1,
			Status:      "交易成功",
			OrderTime:   "2026-06-15 10:20:30",
			ImageURL:         "https://img.alicdn.com/a.jpg",
			ItemURL:          "https://detail.tmall.com/item.htm?id=1",
			OrderURL:         "https://buyertrade.taobao.com/trade/detail.htm?id=9001",
			AddressFP:        "abc123def456",
			AddressRegion:    "上海市 · 浦东新区 · 世纪大道",
			AddressRecipient: "张*",
		},
		{
			Platform:    model.PlatformJD,
			OrderID:     "JD-9002",
			ItemIndex:   1,
			Title:       "罗技 MX Master 3S 鼠标",
			SKU:         "石墨黑",
			ShopName:    "罗技京东自营",
			Price:       599.00,
			TotalAmount: 1198.00,
			Quantity:    2,
			Status:      "已完成",
			OrderTime:   "2026-06-20 18:00:00",
			ImageURL:    "https://img14.360buyimg.com/b.jpg",
			ItemURL:     "https://item.jd.com/123.html",
			OrderURL:    "https://order.jd.com/center/list.action",
		},
	}

	if err := ExportOrdersCSV(outPath, want); err != nil {
		t.Fatalf("ExportOrdersCSV: %v", err)
	}

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read exported csv: %v", err)
	}
	if !bytes.HasPrefix(raw, utf8BOM) {
		t.Fatalf("exported CSV missing UTF-8 BOM prefix")
	}
	headerLine := strings.SplitN(string(bytes.TrimPrefix(raw, utf8BOM)), "\n", 2)[0]
	if !strings.Contains(headerLine, "平台,订单号,商品序号,商品名称") {
		t.Errorf("unexpected Chinese CSV header: %q", headerLine)
	}

	got, err := ImportOrdersFile(outPath)
	if err != nil {
		t.Fatalf("ImportOrdersFile(csv): %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("imported %d items, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Platform != want[i].Platform ||
			got[i].OrderID != want[i].OrderID ||
			got[i].ItemIndex != want[i].ItemIndex ||
			got[i].Title != want[i].Title ||
			got[i].SKU != want[i].SKU ||
			got[i].ShopName != want[i].ShopName ||
			got[i].Price != want[i].Price ||
			got[i].TotalAmount != want[i].TotalAmount ||
			got[i].Quantity != want[i].Quantity ||
			got[i].Status != want[i].Status ||
			got[i].OrderTime != want[i].OrderTime ||
			got[i].ImageURL != want[i].ImageURL ||
			got[i].ItemURL != want[i].ItemURL ||
			got[i].OrderURL != want[i].OrderURL ||
			got[i].AddressFP != want[i].AddressFP ||
			got[i].AddressRegion != want[i].AddressRegion ||
			got[i].AddressRecipient != want[i].AddressRecipient {
			t.Errorf("item[%d] mismatch:\ngot:  %+v\nwant: %+v", i, got[i], want[i])
		}
	}
}

func TestImportCSVFlexibleAliases(t *testing.T) {
	csvContent := strings.Join([]string{
		"来源,订单编号,商品标题,规格,店铺,金额,数量,状态,下单时间",
		"淘宝,TB-111,保温水杯,500ml,官方店,¥189.00,1,交易成功,2026-04-01 12:00:00",
		`京东,JD-222,机械键盘,青轴,京东自营,"￥1,299.50",1,已完成,2026-04-02 15:30:00`,
		"拼多多,,抽纸整箱,24包,维达旗舰店,42.90,2,已签收,2026-04-03 09:00:00",
	}, "\n")

	path := filepath.Join(t.TempDir(), "custom.csv")
	if err := os.WriteFile(path, []byte(csvContent), 0o644); err != nil {
		t.Fatalf("write csv: %v", err)
	}

	items, err := ImportOrdersFile(path)
	if err != nil {
		t.Fatalf("ImportOrdersFile: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}

	if items[0].Platform != model.PlatformTaobao || items[0].TotalAmount != 189.0 || items[0].Price != 189.0 {
		t.Errorf("row 0 unexpected: %+v", items[0])
	}
	if items[1].Platform != model.PlatformJD || items[1].TotalAmount != 1299.5 {
		t.Errorf("row 1 unexpected: %+v", items[1])
	}
	if items[2].Platform != model.PlatformPDD || !strings.HasPrefix(items[2].OrderID, "IMP-") || items[2].Price != 21.45 {
		t.Errorf("row 2 unexpected: %+v", items[2])
	}
}

func TestImportJSONArrayObjectAndSingle(t *testing.T) {
	dir := t.TempDir()

	// 1. JSON array with mixed camelCase and snake_case + string numbers.
	arrPath := filepath.Join(dir, "array.json")
	arrData := `[
		{
			"platform": "天猫",
			"orderId": "TB-JSON-1",
			"title": "蓝牙耳机",
			"sku": "白色",
			"shopName": "音频旗舰店",
			"price": "299.00",
			"totalAmount": 299.0,
			"quantity": 1,
			"status": "交易成功",
			"orderTime": "2026-05-10 10:00:00"
		},
		{
			"platform": "jd",
			"order_id": "JD-JSON-2",
			"title": "固态硬盘",
			"shop_name": "京东自营",
			"total_amount": "899.50",
			"quantity": "1",
			"order_time": "2026-05-12 20:00:00"
		}
	]`
	if err := os.WriteFile(arrPath, append(utf8BOM, []byte(arrData)...), 0o644); err != nil {
		t.Fatalf("write array.json: %v", err)
	}
	items, err := ImportOrdersFile(arrPath)
	if err != nil {
		t.Fatalf("ImportOrdersFile(array.json): %v", err)
	}
	if len(items) != 2 || items[0].Platform != model.PlatformTaobao || items[1].TotalAmount != 899.5 {
		t.Fatalf("unexpected array import: %+v", items)
	}

	// 2. JSON wrapper object {"orders": [...]}.
	wrapPath := filepath.Join(dir, "wrapper.json")
	wrapData := `{"orders":[{"platform":"拼多多","orderId":"PDD-W-1","title":"咖啡豆","price":58.5,"quantity":2}]}`
	if err := os.WriteFile(wrapPath, []byte(wrapData), 0o644); err != nil {
		t.Fatalf("write wrapper.json: %v", err)
	}
	items, err = ImportOrdersFile(wrapPath)
	if err != nil {
		t.Fatalf("ImportOrdersFile(wrapper.json): %v", err)
	}
	if len(items) != 1 || items[0].Platform != model.PlatformPDD || items[0].TotalAmount != 117.0 {
		t.Fatalf("unexpected wrapper import: %+v", items)
	}

	// 3. Single JSON order object.
	singlePath := filepath.Join(dir, "single.json")
	singleData := `{"platform":"jd","orderId":"JD-S-1","title":"护眼台灯","totalAmount":399}`
	if err := os.WriteFile(singlePath, []byte(singleData), 0o644); err != nil {
		t.Fatalf("write single.json: %v", err)
	}
	items, err = ImportOrdersFile(singlePath)
	if err != nil {
		t.Fatalf("ImportOrdersFile(single.json): %v", err)
	}
	if len(items) != 1 || items[0].OrderID != "JD-S-1" || items[0].Price != 399 {
		t.Fatalf("unexpected single import: %+v", items)
	}
}

func TestImportErrors(t *testing.T) {
	dir := t.TempDir()

	if _, err := ImportOrdersFile(filepath.Join(dir, "missing.csv")); err == nil {
		t.Errorf("expected error for missing file")
	}

	emptyPath := filepath.Join(dir, "empty.csv")
	_ = os.WriteFile(emptyPath, []byte("   "), 0o644)
	if _, err := ImportOrdersFile(emptyPath); err == nil {
		t.Errorf("expected error for empty file")
	}

	badJSON := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(badJSON, []byte(`{"orders": [broken`), 0o644)
	if _, err := ImportOrdersFile(badJSON); err == nil {
		t.Errorf("expected error for malformed JSON")
	}
}

func TestCSVMultiItemPriceGuardTimeNormalizationAndFormulaInjection(t *testing.T) {
	dir := t.TempDir()

	// 1. Multi-item order with Price=0 must NOT have TotalAmount copied into each item's Price,
	//    while single-item order still infers Price = TotalAmount / Quantity.
	//    Also verify OrderTime normalization across slash, single-digit, and ISO-8601 formats.
	csvContent := strings.Join([]string{
		"平台,订单号,商品序号,商品名称,单价,实付总额,数量,状态,下单时间",
		"jd,JD-MULTI-1,0,主商品,0,103.50,1,已完成,2026/6/9 8:05:3",
		"jd,JD-MULTI-1,1,赠品,0,103.50,1,已完成,2026-6-9",
		"pdd,PDD-SINGLE-1,0,单品,0,80.00,2,已签收,2026-06-15T10:20:30+08:00",
	}, "\n")
	inPath := filepath.Join(dir, "multi_and_dates.csv")
	if err := os.WriteFile(inPath, []byte(csvContent), 0o644); err != nil {
		t.Fatalf("write csv: %v", err)
	}

	items, err := ImportOrdersFile(inPath)
	if err != nil {
		t.Fatalf("ImportOrdersFile: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}
	if items[0].Price != 0 || items[1].Price != 0 {
		t.Errorf("multi-item orders with Price=0 must not copy TotalAmount, got prices %.2f / %.2f", items[0].Price, items[1].Price)
	}
	if items[2].Price != 40.0 {
		t.Errorf("single-item order expected inferred Price=40.00, got %.2f", items[2].Price)
	}
	if items[0].OrderTime != "2026-06-09 08:05:03" ||
		items[1].OrderTime != "2026-06-09 00:00:00" ||
		items[2].OrderTime != "2026-06-15 10:20:30" {
		t.Errorf("unexpected normalized OrderTimes: %q, %q, %q", items[0].OrderTime, items[1].OrderTime, items[2].OrderTime)
	}

	// 2. CSV formula injection neutralization on export
	outPath := filepath.Join(dir, "safe.csv")
	err = ExportOrdersCSV(outPath, []model.OrderItem{
		{
			Platform:         model.PlatformTaobao,
			OrderID:          "TB-SAFE-1",
			Title:            "=CMD|' /C calc'!A0",
			SKU:              "+123",
			ShopName:         "-EvilShop",
			Status:           "@SUM(1+1)",
			OrderTime:        "2026-06-01 12:00:00",
			AddressFP:        "1234567890ab",
			AddressRegion:    "=HYPERLINK(\"http://evil\")",
			AddressRecipient: "+张*",
		},
	})
	if err != nil {
		t.Fatalf("ExportOrdersCSV: %v", err)
	}
	rawBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	content := string(rawBytes)
	for _, wantEscaped := range []string{"'=CMD|", "'+123", "'-EvilShop", "'@SUM(1+1)", "'=HYPERLINK", "'+张*"} {
		if !strings.Contains(content, wantEscaped) {
			t.Errorf("expected CSV formula neutralization %q in output:\n%s", wantEscaped, content)
		}
	}
}
