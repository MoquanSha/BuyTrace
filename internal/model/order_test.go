package model

import (
	"strings"
	"testing"
	"time"
)

func TestComputeAddressFingerprint(t *testing.T) {
	// Empty inputs return empty strings.
	fp, region, rec := ComputeAddressFingerprint("", "", "", "", "", "")
	if fp != "" || region != "" || rec != "" {
		t.Fatalf("expected all empty, got fp=%q region=%q rec=%q", fp, region, rec)
	}

	// Normalization of whitespace/punctuation yields identical fingerprint.
	fp1, reg1, rec1 := ComputeAddressFingerprint("上海市", "上海市", "浦东新区", "上海市浦东新区张江路100号5栋201室", "张三", "138****1234")
	fp2, reg2, rec2 := ComputeAddressFingerprint(" 上海 市 ", "上海 市", "浦东·新区", "上海市 浦东新区 张江路100号5栋201室", " 张 三 ", "138-****-1234")
	if len(fp1) != 12 {
		t.Fatalf("expected 12-char hex fp, got %q (len=%d)", fp1, len(fp1))
	}
	if fp1 != fp2 {
		t.Errorf("expected normalized fps to match: %q != %q", fp1, fp2)
	}
	if !strings.HasPrefix(reg1, "上海市 · 浦东新区") || !strings.Contains(reg1, "张江路") {
		t.Errorf("expected region with sanitized hint, got %q", reg1)
	}
	if strings.Contains(reg1, "100") || strings.Contains(reg1, "201") {
		t.Errorf("region must not leak building/room numbers, got %q", reg1)
	}
	if reg2 == "" {
		t.Errorf("expected non-empty reg2")
	}
	if rec1 != "张*" || rec2 != "张*" {
		t.Errorf("expected masked recipient 张*, got %q / %q", rec1, rec2)
	}

	// Two distinct addresses in the same city/district with the same recipient MUST produce distinct fps.
	fpA, regA, _ := ComputeAddressFingerprint("上海市", "上海市", "浦东新区", "上海市浦东新区世纪大道88号", "张三", "138****1234")
	if fpA == fp1 {
		t.Errorf("expected different addresses in same district to produce distinct fps, both got %q", fpA)
	}
	if !strings.Contains(regA, "世纪大道") {
		t.Errorf("expected hint 世纪大道 in %q", regA)
	}

	// Province + City + District (non-municipality)
	fp3, reg3, rec3 := ComputeAddressFingerprint("广东省", "深圳市", "南山区", "", "Alice", "139****0000")
	if len(fp3) != 12 {
		t.Errorf("expected 12-char fp, got %q", fp3)
	}
	if reg3 != "广东省 · 深圳市 · 南山区" {
		t.Errorf("expected %q, got %q", "广东省 · 深圳市 · 南山区", reg3)
	}
	if rec3 != "A*" {
		t.Errorf("expected A*, got %q", rec3)
	}

	// Platform address_id fingerprint fallback
	pidFP, pidReg := ComputePlatformAddressIDFingerprint(PlatformPDD, "9876543210")
	if len(pidFP) != 12 || pidReg != "拼多多地址 #3210" {
		t.Errorf("unexpected platform address_id result: fp=%q reg=%q", pidFP, pidReg)
	}
}

func TestComputeAddressFingerprintCrossPlatformCanonicalization(t *testing.T) {
	// JD vs PDD municipality + province suffix + town/subdistrict + phone masking + fullwidth digits
	jdFP, jdReg, jdRec := ComputeAddressFingerprint(
		"上海", "", "浦东新区",
		"上海浦东新区陆家嘴街道世纪大道１００号５栋２０１室",
		"张三", "138****1234",
	)
	pddFP, pddReg, pddRec := ComputeAddressFingerprint(
		"上海市", "上海市", "浦东新区",
		"世纪大道100号5栋201室",
		"张三", "",
	)
	pddCityAliasFP, pddCityAliasReg, _ := ComputeAddressFingerprint(
		"上海市", "市辖区", "浦东新区",
		"上海市市辖区浦东新区世纪大道100号5栋201室",
		"张*", "13800131234",
	)
	if jdFP == "" || jdFP != pddFP || jdFP != pddCityAliasFP {
		t.Fatalf("expected identical fps across JD/PDD variants: jd=%q pdd=%q pddAlias=%q", jdFP, pddFP, pddCityAliasFP)
	}
	wantReg := "上海市 · 浦东新区 · 世纪大道"
	if jdReg != wantReg || pddReg != wantReg || pddCityAliasReg != wantReg {
		t.Errorf("expected clean region %q, got jd=%q pdd=%q pddAlias=%q", wantReg, jdReg, pddReg, pddCityAliasReg)
	}
	if jdRec != "张*" || pddRec != "张*" {
		t.Errorf("expected 张*, got jd=%q pdd=%q", jdRec, pddRec)
	}

	// Non-municipality province suffix mismatch must NOT leak "省" or leading 街道/镇
	jdJSFP, jdJSReg, _ := ComputeAddressFingerprint(
		"江苏", "南京", "江宁区",
		"江苏省南京市江宁区秣陵街道天元东路88号",
		"王五", "137****9999",
	)
	pddJSFP, pddJSReg, _ := ComputeAddressFingerprint(
		"江苏省", "南京市", "江宁区",
		"天元东路88号",
		"王五", "13711119999",
	)
	if jdJSFP != pddJSFP {
		t.Fatalf("expected Jiangsu JD/PDD fps to match: jd=%q pdd=%q", jdJSFP, pddJSFP)
	}
	wantJSReg := "江苏省 · 南京市 · 江宁区 · 天元东路"
	if jdJSReg != wantJSReg || pddJSReg != wantJSReg {
		t.Errorf("expected %q without leaked 省/街道, got jd=%q pdd=%q", wantJSReg, jdJSReg, pddJSReg)
	}

	// Autonomous region + 街道办事处
	arFP1, arReg1, _ := ComputeAddressFingerprint(
		"广西", "南宁市", "青秀区",
		"广西壮族自治区南宁市青秀区新竹街道办事处民族大道66号",
		"李四", "",
	)
	arFP2, arReg2, _ := ComputeAddressFingerprint(
		"广西壮族自治区", "南宁", "青秀区",
		"民族大道66号",
		"李四", "139****0001",
	)
	if arFP1 != arFP2 {
		t.Fatalf("expected Guangxi fps to match: %q != %q", arFP1, arFP2)
	}
	if arReg1 != "广西壮族自治区 · 南宁市 · 青秀区 · 民族大道" || arReg2 != arReg1 {
		t.Errorf("unexpected Guangxi regions: %q / %q", arReg1, arReg2)
	}

	// Detail that is only town + house number must NOT leak "号" as hint
	_, regNumOnly, _ := ComputeAddressFingerprint("江苏省", "南京市", "江宁区", "秣陵街道9号", "王五", "")
	if regNumOnly != "江苏省 · 南京市 · 江宁区" {
		t.Errorf("expected no numeric/号 hint, got %q", regNumOnly)
	}
}

func TestClassifyStatusComprehensive(t *testing.T) {
	cases := []struct {
		status string
		want   string
	}{
		// Empty
		{"", ""},
		{"   ", ""},

		// Rejected / cancelled refunds & closed after-sales -> received
		{"退款关闭", StatusCategoryReceived},
		{"退款取消", StatusCategoryReceived},
		{"退款失败", StatusCategoryReceived},
		{"撤销退款", StatusCategoryReceived},
		{"售后关闭", StatusCategoryReceived},

		// Partial refund -> received
		{"部分退款", StatusCategoryReceived},
		{"部分退款成功", StatusCategoryReceived},

		// Completed exchange -> received
		{"换货成功", StatusCategoryReceived},

		// Active exchanges & open disputes -> shipping (NOT closed)
		{"待用户寄回换货商品", StatusCategoryShipping},
		{"换货中", StatusCategoryShipping},
		{"换货待发货", StatusCategoryShipping},
		{"换货待收货", StatusCategoryShipping},
		{"待用户处理售后申请", StatusCategoryShipping},
		{"售后处理中", StatusCategoryShipping},
		{"退款申请中", StatusCategoryShipping},
		{"维权中", StatusCategoryShipping},

		// Closed / refunded / cancelled / failed
		{"退货退款", StatusCategoryClosed},
		{"退款成功", StatusCategoryClosed},
		{"极速退款", StatusCategoryClosed},
		{"已退款", StatusCategoryClosed},
		{"仅退款", StatusCategoryClosed},
		{"拼单失败", StatusCategoryClosed},
		{"未成团", StatusCategoryClosed},
		{"交易失败", StatusCategoryClosed},
		{"交易关闭", StatusCategoryClosed},
		{"已取消", StatusCategoryClosed},
		{"已关闭", StatusCategoryClosed},
		{"订单关闭", StatusCategoryClosed},
		{"已作废", StatusCategoryClosed},
		{"已过期", StatusCategoryClosed},
		{"拒收", StatusCategoryClosed},

		// Signed-for BEFORE 待确认收货
		{"已签收，待确认收货", StatusCategoryReceived},
		{"待确认收货", StatusCategoryShipping},
		{"等待买家确认收货", StatusCategoryShipping},

		// Shipping
		{"待收货", StatusCategoryShipping},
		{"等待收货", StatusCategoryShipping},
		{"卖家已发货", StatusCategoryShipping},
		{"卖家部分发货", StatusCategoryShipping},
		{"部分发货", StatusCategoryShipping},
		{"已发货", StatusCategoryShipping},
		{"已发出", StatusCategoryShipping},
		{"已揽件", StatusCategoryShipping},
		{"运输中", StatusCategoryShipping},
		{"派送中", StatusCategoryShipping},
		{"派件中", StatusCategoryShipping},
		{"派件", StatusCategoryShipping},
		{"清关中", StatusCategoryShipping},
		{"自提", StatusCategoryShipping},
		{"请上门自提", StatusCategoryShipping},
		{"待自提", StatusCategoryShipping},

		// Pending
		{"待付款", StatusCategoryPending},
		{"等待付款", StatusCategoryPending},
		{"等待买家付款", StatusCategoryPending},
		{"待买家付款", StatusCategoryPending},
		{"未支付", StatusCategoryPending},
		{"待支付", StatusCategoryPending},
		{"待发货", StatusCategoryPending},
		{"等待发货", StatusCategoryPending},
		{"等待卖家发货", StatusCategoryPending},
		{"待卖家发货", StatusCategoryPending},
		{"等待商家发货", StatusCategoryPending},
		{"待出库", StatusCategoryPending},
		{"备货中", StatusCategoryPending},
		{"出库中", StatusCategoryPending},
		{"待分享", StatusCategoryPending},
		{"待分享，差2人", StatusCategoryPending},
		{"待成团", StatusCategoryPending},
		{"待拼单", StatusCategoryPending},
		{"拼单成功，待发货", StatusCategoryPending},
		{"已支付", StatusCategoryPending},
		{"已付款", StatusCategoryPending},
		{"预售", StatusCategoryPending},

		// Received
		{"已签收", StatusCategoryReceived},
		{"已收货", StatusCategoryReceived},
		{"交易成功", StatusCategoryReceived},
		{"已完成", StatusCategoryReceived},
		{"已提货", StatusCategoryReceived},
		{"待评价", StatusCategoryReceived},
		{"已评价", StatusCategoryReceived},
		{"拼过2次", StatusCategoryReceived},
		{"电子券码已使用", StatusCategoryReceived},
		{"已核销", StatusCategoryReceived},
	}

	for _, tc := range cases {
		if got := ClassifyStatus(tc.status); got != tc.want {
			t.Errorf("ClassifyStatus(%q) = %q, want %q", tc.status, got, tc.want)
		}
	}
}

func TestSanitizeDeliveryHint(t *testing.T) {
	got := SanitizeDeliveryHint("快递员 13812345678 正在派送中，预计明天送达")
	if strings.Contains(got, "138") || !strings.Contains(got, "预计明天送达") {
		t.Errorf("expected phone stripped and ETA preserved, got %q", got)
	}
	got2 := SanitizeDeliveryHint("已到达菜鸟驿站(139****8888)，请尽快取件")
	if strings.Contains(got2, "139") || strings.Contains(got2, "8888") {
		t.Errorf("expected masked phone stripped, got %q", got2)
	}
	longHint := SanitizeDeliveryHint("快件已从上海浦东新区转运中心发出正在发往北京朝阳区分拨中心预计后天上午送达")
	if len([]rune(longHint)) > 32 {
		t.Errorf("expected <= 32 runes, got %d (%q)", len([]rune(longHint)), longHint)
	}
}

func TestExtractPickupCodeStationAndETA(t *testing.T) {
	if got := ExtractPickupCode("取件码884210"); got != "884210" {
		t.Errorf("ExtractPickupCode simple = %q, want 884210", got)
	}
	if got := ExtractPickupCode("【菜鸟驿站】请凭取件码：3-2-4018 领取"); got != "3-2-4018" {
		t.Errorf("ExtractPickupCode hyphen = %q, want 3-2-4018", got)
	}
	if got := ExtractPickupCode("您的订单正在运输中"); got != "" {
		t.Errorf("ExtractPickupCode empty = %q, want empty", got)
	}
	if got := ExtractPickupStation("您的订单在京东【星河花园社区14收发室丰巢柜2号柜】投递完成"); got != "丰巢快递柜" {
		t.Errorf("ExtractPickupStation = %q, want 丰巢快递柜", got)
	}
	if got := ExtractPickupStation("已存放在菜鸟驿站请及时取件"); got != "菜鸟驿站" {
		t.Errorf("ExtractPickupStation cainiao = %q, want 菜鸟驿站", got)
	}

	ref := time.Date(2026, 12, 9, 19, 30, 0, 0, time.Local)
	etaCases := []struct {
		in   string
		want string
	}{
		{"预计今天送达", "2026-12-09"},
		{"预计明天送达", "2026-12-10"},
		{"承诺后天送达", "2026-12-11"},
		{"预计大后天到达", "2026-12-12"},
		{"预计【12月10日】到达", "2026-12-10"},
		{"预计1月2日送达", "2027-01-02"},
		{"已发货", ""},
	}
	for _, tc := range etaCases {
		if got := ParseETADate(tc.in, ref); got != tc.want {
			t.Errorf("ParseETADate(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestExtractDeliveredHintAndRecent7DayHelper(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"您的订单已送达至【家门口】。如有疑问您可以联系配送员", "已送达 · 家门口"},
		{"您的订单已送达，如有疑问您可以联系配送员", "已送达 · 待确认"},
		{"【上海市】您的快件已投递，收件人：家门口，如有疑问请电联快递员", "已送达 · 家门口"},
		{"您的快件已代收【物业代收，门口】，如有疑问请电联快递员", "已送达 · 物业门口"},
		{"您的快件已由【门口】签收，如有疑问请联系派件员", "已送达 · 家门口"},
		{"您的快件已领取，收件人在[丰巢](社区丰巢柜2号柜)取件", "已取件 · 丰巢快递柜"},
		{"您的快件已由【未收到联】 收取,如遇问题请联系快递员【张师傅…", "已送达 · 待确认"},
	}
	for _, tc := range cases {
		if got := ExtractDeliveredHint(tc.in); got != tc.want {
			t.Errorf("ExtractDeliveredHint(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got := SanitizeDeliveryHint(tc.in); got != tc.want {
			t.Errorf("SanitizeDeliveryHint(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	ref := time.Date(2026, 12, 9, 20, 30, 0, 0, time.Local)
	if !IsWithinRecentDays("2026-12-03 09:26:52", 7, ref) {
		t.Errorf("expected 2026-12-03 within last 7 days of 2026-12-09")
	}
	if IsWithinRecentDays("2026-12-02 23:59:59", 7, ref) {
		t.Errorf("expected 2026-12-02 outside last 7 days of 2026-12-09")
	}
}
