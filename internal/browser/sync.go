package browser

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"

	"buytrace/internal/model"
)

const (
	loginWaitTimeout = 3 * time.Minute
	authPollInterval = 800 * time.Millisecond
	defaultMaxPages  = 25
)

// ProgressFunc receives live synchronization and login progress events.
type ProgressFunc func(model.SyncProgressEvent)

// HasOrderFunc reports whether an order already exists in local storage for incremental stop.
type HasOrderFunc func(platform, orderID string) (bool, error)

// SaveBatchFunc persists a batch of parsed order items and returns inserted/updated counts.
type SaveBatchFunc func(items []model.OrderItem) (inserted, updated int, err error)

// UpdateStatusFunc updates the status of active items matching (platform, orderID, itemHint)
// in local storage and returns the number of updated rows.
type UpdateStatusFunc func(platform, orderID, itemHint, status string) (int, error)

// UpdateLogisticsFunc updates pickup code, pickup station, ETA date, and delivery hint
// for active non-closed rows of (platform, orderID).
type UpdateLogisticsFunc func(platform, orderID, pickupCode, pickupStation, etaDate, deliveryHint string) (int, error)

// SyncManager coordinates browser login sessions and order synchronization across platforms.
type SyncManager struct {
	profileBaseDir string
	emit           ProgressFunc

	mu               sync.Mutex
	running          map[string]context.CancelFunc
	statusUpdater    UpdateStatusFunc
	logisticsUpdater UpdateLogisticsFunc
}

// NewSyncManager creates a SyncManager storing persistent Chrome profiles under profileBaseDir.
func NewSyncManager(profileBaseDir string, emit ProgressFunc) *SyncManager {
	return &SyncManager{
		profileBaseDir: profileBaseDir,
		emit:           emit,
		running:        make(map[string]context.CancelFunc),
	}
}

// ProfileDir returns the persistent Chrome profile directory for the given platform.
// If profileBaseDir already ends with "profiles", it uses <profileBaseDir>/<platform>;
// otherwise it uses <profileBaseDir>/profiles/<platform>.
func (m *SyncManager) ProfileDir(platform string) string {
	clean := filepath.Clean(m.profileBaseDir)
	if filepath.Base(clean) == "profiles" {
		return filepath.Join(clean, platform)
	}
	return filepath.Join(clean, "profiles", platform)
}

func (m *SyncManager) send(ev model.SyncProgressEvent) {
	if m.emit != nil {
		m.emit(ev)
	}
}

// SetStatusUpdater registers a callback used by after-sales reconciliation passes
// to update stored order item statuses.
func (m *SyncManager) SetStatusUpdater(fn UpdateStatusFunc) {
	m.mu.Lock()
	m.statusUpdater = fn
	m.mu.Unlock()
}

func (m *SyncManager) hasStatusUpdater() bool {
	m.mu.Lock()
	ok := m.statusUpdater != nil
	m.mu.Unlock()
	return ok
}

func (m *SyncManager) updateItemStatus(platform, orderID, itemHint, status string) (int, error) {
	m.mu.Lock()
	fn := m.statusUpdater
	m.mu.Unlock()
	if fn == nil {
		return 0, nil
	}
	return fn(platform, orderID, itemHint, status)
}

// SetLogisticsUpdater registers a callback used by platform adapters to store
// extracted pickup codes, pickup stations, ETA dates, and delivery hints.
func (m *SyncManager) SetLogisticsUpdater(fn UpdateLogisticsFunc) {
	m.mu.Lock()
	m.logisticsUpdater = fn
	m.mu.Unlock()
}

func (m *SyncManager) updateOrderLogistics(platform, orderID, pickupCode, pickupStation, etaDate, deliveryHint string) (int, error) {
	m.mu.Lock()
	fn := m.logisticsUpdater
	m.mu.Unlock()
	if fn == nil {
		return 0, nil
	}
	return fn(platform, orderID, pickupCode, pickupStation, etaDate, deliveryHint)
}

func (m *SyncManager) acquire(ctx context.Context, platform string) (context.Context, func(), error) {
	if !isSupportedPlatform(platform) {
		return nil, nil, fmt.Errorf("不支持的平台: %s", platform)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	m.mu.Lock()
	if _, busy := m.running[platform]; busy {
		m.mu.Unlock()
		return nil, nil, fmt.Errorf("%s 正在运行登录或同步任务，请稍候", platformDisplayName(platform))
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.running[platform] = cancel
	m.mu.Unlock()

	release := func() {
		cancel()
		m.mu.Lock()
		delete(m.running, platform)
		m.mu.Unlock()
	}
	return runCtx, release, nil
}

// Cancel cancels all currently running login or sync tasks.
func (m *SyncManager) Cancel() {
	m.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(m.running))
	for _, cancel := range m.running {
		cancels = append(cancels, cancel)
	}
	m.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
}

// ErrBrowserClosed is returned when the user closes the browser window/tab during login or manual auth.
var ErrBrowserClosed = errors.New("浏览器窗口已关闭，操作已取消")

func isTargetClosedError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, kw := range []string{
		"target closed",
		"no target with given id",
		"session with given id not found",
		"session closed",
		"inspected target navigated or closed",
		"browser has been closed",
		"use of closed network connection",
		"websocket: close",
		"connection reset by peer",
		"broken pipe",
		"unexpected eof",
	} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return msg == "eof" || strings.HasSuffix(msg, ": eof")
}

func watchPageClosed(ctx context.Context, browser *rod.Browser, page *rod.Page) (context.Context, *atomic.Bool, func()) {
	watchCtx, cancel := context.WithCancel(ctx)
	var closed atomic.Bool
	if browser == nil || page == nil {
		return watchCtx, &closed, cancel
	}
	targetID := page.TargetID
	go func() {
		wait := browser.Context(watchCtx).EachEvent(func(e *proto.TargetTargetDestroyed) bool {
			if e != nil && e.TargetID == targetID {
				closed.Store(true)
				cancel()
				return true
			}
			return false
		})
		wait()
	}()
	return watchCtx, &closed, cancel
}

func snapshotAllCookies(ctx context.Context, page *rod.Page) []*proto.NetworkCookie {
	if page == nil {
		return nil
	}
	p := page.Context(ctx).Timeout(3 * time.Second)
	if res, err := (proto.StorageGetCookies{}).Call(p); err == nil && res != nil && len(res.Cookies) > 0 {
		return res.Cookies
	}
	if res, err := (proto.NetworkGetAllCookies{}).Call(p); err == nil && res != nil && len(res.Cookies) > 0 {
		return res.Cookies
	}
	if cookies, err := p.Cookies(nil); err == nil {
		return cookies
	}
	return nil
}

func restoreCookiesOnPage(ctx context.Context, page *rod.Page, cookies []*proto.NetworkCookie) error {
	if page == nil || len(cookies) == 0 {
		return nil
	}
	params := proto.CookiesToParams(cookies)
	if len(params) == 0 {
		return nil
	}
	return (proto.NetworkSetCookies{Cookies: params}).Call(page.Context(ctx))
}

var persistedCookieDomains = []string{
	"taobao.com",
	"tmall.com",
	"jd.com",
	"yangkeduo.com",
	"pinduoduo.com",
}

func isPlatformCookieDomain(domain string) bool {
	d := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(domain), "."))
	if d == "" {
		return false
	}
	for _, base := range persistedCookieDomains {
		if d == base || strings.HasSuffix(d, "."+base) {
			return true
		}
	}
	return false
}

func buildPersistentSessionCookieParams(cookies []*proto.NetworkCookie, now time.Time) []*proto.NetworkCookieParam {
	if len(cookies) == 0 {
		return nil
	}
	expires := proto.TimeSinceEpoch(now.Add(30 * 24 * time.Hour).Unix())
	params := make([]*proto.NetworkCookieParam, 0, len(cookies))
	for _, c := range cookies {
		if c == nil || c.Name == "" || c.Domain == "" {
			continue
		}
		if !isPlatformCookieDomain(c.Domain) {
			continue
		}
		if !c.Session && c.Expires > 0 {
			continue
		}
		path := c.Path
		if path == "" {
			path = "/"
		}
		p := &proto.NetworkCookieParam{
			Name:     c.Name,
			Value:    c.Value,
			Path:     path,
			Secure:   c.Secure,
			HTTPOnly: c.HTTPOnly,
			SameSite: c.SameSite,
			Expires:  expires,
			Priority: c.Priority,
		}
		if strings.HasPrefix(c.Domain, ".") {
			p.Domain = c.Domain
		} else {
			p.URL = "https://" + c.Domain + path
		}
		params = append(params, p)
	}
	return params
}

// persistSessionCookies promotes platform session cookies (such as Taobao's cookie2 and _tb_token_)
// to 30-day persistent cookies so Chrome writes them with is_persistent=1 and preserves login across restarts.
func persistSessionCookies(ctx context.Context, page *rod.Page, platform string) {
	if page == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	persistCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	cookies := snapshotAllCookies(persistCtx, page)
	params := buildPersistentSessionCookieParams(cookies, time.Now())
	if len(params) == 0 {
		return
	}

	p := page.Context(persistCtx)
	if err := (proto.NetworkSetCookies{Cookies: params}).Call(p); err != nil {
		// Fallback to setting individually so one rejected cookie never blocks auth tokens.
		for _, cp := range params {
			_ = (proto.NetworkSetCookies{Cookies: []*proto.NetworkCookieParam{cp}}).Call(p)
		}
	}

	select {
	case <-time.After(250 * time.Millisecond):
	case <-persistCtx.Done():
	}
}

func restoreCookiesInProfile(ctx context.Context, profileDir string, cookies []*proto.NetworkCookie) error {
	if profileDir == "" || len(cookies) == 0 {
		return nil
	}
	params := proto.CookiesToParams(cookies)
	if len(params) == 0 {
		return nil
	}
	browser, cleanup, err := LaunchBrowser(ctx, profileDir, true, false)
	if err != nil {
		return err
	}
	defer cleanup()

	page, err := browser.Context(ctx).Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		return err
	}
	_ = (proto.NetworkEnable{}).Call(page)
	if err := (proto.NetworkSetCookies{Cookies: params}).Call(page.Context(ctx)); err != nil {
		return err
	}
	select {
	case <-time.After(300 * time.Millisecond):
	case <-ctx.Done():
	}
	return nil
}

// LoginPlatform opens a visible browser window for the user to log in to the specified platform,
// waits up to 3 minutes for login completion, persists the browser session, and closes cleanly.
func (m *SyncManager) LoginPlatform(ctx context.Context, platform string) error {
	runCtx, release, err := m.acquire(ctx, platform)
	if err != nil {
		return err
	}
	defer release()

	loginCtx, cancelTimeout := context.WithTimeout(runCtx, loginWaitTimeout)
	defer cancelTimeout()

	m.send(model.SyncProgressEvent{
		Platform: platform,
		Stage:    "launching",
		Message:  fmt.Sprintf("正在打开 %s 登录窗口...", platformDisplayName(platform)),
	})

	// Use desktop Chrome UA for PDD login so "扫码登录" (PDD App / WeChat QR scan) is available.
	browser, cleanup, err := LaunchBrowser(loginCtx, m.ProfileDir(platform), false, false)
	if err != nil {
		m.send(model.SyncProgressEvent{
			Platform: platform,
			Stage:    "error",
			Message:  err.Error(),
			Done:     true,
			Error:    err.Error(),
		})
		return err
	}
	defer cleanup()

	page, err := newStealthPage(loginCtx, browser, false)
	if err != nil {
		m.send(model.SyncProgressEvent{
			Platform: platform,
			Stage:    "error",
			Message:  err.Error(),
			Done:     true,
			Error:    err.Error(),
		})
		return err
	}

	watchCtx, windowClosed, stopWatch := watchPageClosed(loginCtx, browser, page)
	defer stopWatch()

	// Snapshot existing cookies before clearing so a cancelled/closed login never destroys a valid session.
	_ = (proto.NetworkEnable{}).Call(page)
	cookieSnapshot := snapshotAllCookies(loginCtx, page)

	loginSucceeded := false
	defer func() {
		if loginSucceeded || len(cookieSnapshot) == 0 {
			return
		}
		restoreCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := restoreCookiesOnPage(restoreCtx, page, cookieSnapshot); err != nil {
			cleanup()
			_ = restoreCookiesInProfile(restoreCtx, m.ProfileDir(platform), cookieSnapshot)
		}
	}()

	// Clear old cookies and origin storage when explicitly re-logging in so switching accounts never auto-closes immediately.
	_ = (proto.NetworkClearBrowserCookies{}).Call(page)
	for _, origin := range platformOrigins(platform) {
		_ = (proto.StorageClearDataForOrigin{
			Origin:       origin,
			StorageTypes: "local_storage,indexeddb",
		}).Call(page)
	}

	targetURL := platformLoginURL(platform)
	if err := page.Context(watchCtx).Navigate(targetURL); err != nil {
		if windowClosed.Load() || isTargetClosedError(err) {
			err = ErrBrowserClosed
		} else {
			err = fmt.Errorf("打开 %s 页面失败: %w", platformDisplayName(platform), err)
		}
		m.send(model.SyncProgressEvent{
			Platform: platform,
			Stage:    "error",
			Message:  err.Error(),
			Done:     true,
			Error:    err.Error(),
		})
		return err
	}
	_ = page.Context(watchCtx).Timeout(10 * time.Second).WaitLoad()

	loginHint := fmt.Sprintf("请在弹出的浏览器中扫码登录 %s（最长等待 3 分钟）...", platformDisplayName(platform))
	if platform == model.PlatformPDD {
		loginHint = "请在弹出的浏览器中点击「扫码登录」并用拼多多 App 或微信扫码（最长等待 3 分钟）..."
	}
	m.send(model.SyncProgressEvent{
		Platform: platform,
		Stage:    "waiting_login",
		Message:  loginHint,
	})

	ticker := time.NewTicker(authPollInterval)
	defer ticker.Stop()

	for {
		loggedIn, checkErr := isPlatformLoggedIn(watchCtx, page, platform)
		if checkErr != nil && isTargetClosedError(checkErr) {
			windowClosed.Store(true)
			stopWatch()
		} else if checkErr == nil && loggedIn {
			loginSucceeded = true
			if platform == model.PlatformPDD {
				_ = page.Navigate(pddOrdersURL)
				_ = page.Timeout(6 * time.Second).WaitLoad()
			}
			// Promote session auth cookies (e.g. cookie2, _tb_token_) to persistent before closing.
			persistSessionCookies(watchCtx, page, platform)
			// Allow cookies and storage to flush to disk before closing browser.
			select {
			case <-time.After(1500 * time.Millisecond):
			case <-watchCtx.Done():
			}
			m.send(model.SyncProgressEvent{
				Platform: platform,
				Stage:    "done",
				Message:  fmt.Sprintf("%s 登录成功，会话已保存", platformDisplayName(platform)),
				Done:     true,
			})
			return nil
		}

		select {
		case <-watchCtx.Done():
			var retErr error
			if windowClosed.Load() {
				retErr = ErrBrowserClosed
			} else if errors.Is(loginCtx.Err(), context.DeadlineExceeded) {
				retErr = fmt.Errorf("%s 登录超时（超过 3 分钟），请重试", platformDisplayName(platform))
			} else {
				retErr = fmt.Errorf("%s 登录已取消", platformDisplayName(platform))
			}
			m.send(model.SyncProgressEvent{
				Platform: platform,
				Stage:    "error",
				Message:  retErr.Error(),
				Done:     true,
				Error:    retErr.Error(),
			})
			return retErr
		case <-ticker.C:
		}
	}
}

// SyncPlatform synchronizes orders from the specified platform using the saved Chrome profile.
func (m *SyncManager) SyncPlatform(
	ctx context.Context,
	platform string,
	opts model.SyncOptions,
	hasOrder HasOrderFunc,
	saveBatch SaveBatchFunc,
) (inserted, updated int, err error) {
	runCtx, release, err := m.acquire(ctx, platform)
	if err != nil {
		return 0, 0, err
	}
	defer release()

	if opts.MaxPages <= 0 {
		opts.MaxPages = defaultMaxPages
	}

	m.send(model.SyncProgressEvent{
		Platform: platform,
		Stage:    "launching",
		Message:  fmt.Sprintf("正在启动浏览器准备同步 %s 订单...", platformDisplayName(platform)),
	})

	switch platform {
	case model.PlatformTaobao:
		inserted, updated, err = m.syncTaobao(runCtx, opts, hasOrder, saveBatch)
	case model.PlatformJD:
		inserted, updated, err = m.syncJD(runCtx, opts, hasOrder, saveBatch)
	case model.PlatformPDD:
		inserted, updated, err = m.syncPDD(runCtx, opts, hasOrder, saveBatch)
	default:
		err = fmt.Errorf("不支持的平台: %s", platform)
	}

	if err != nil {
		msg := err.Error()
		if errors.Is(err, context.Canceled) {
			msg = fmt.Sprintf("%s 同步已取消", platformDisplayName(platform))
		}
		m.send(model.SyncProgressEvent{
			Platform: platform,
			Stage:    "error",
			Message:  msg,
			Inserted: inserted,
			Updated:  updated,
			Done:     true,
			Error:    msg,
		})
		return inserted, updated, err
	}

	m.send(model.SyncProgressEvent{
		Platform: platform,
		Stage:    "done",
		Message:  fmt.Sprintf("%s 同步完成：新增 %d 条，更新 %d 条", platformDisplayName(platform), inserted, updated),
		Inserted: inserted,
		Updated:  updated,
		Done:     true,
	})
	return inserted, updated, nil
}

func isSupportedPlatform(platform string) bool {
	return platform == model.PlatformTaobao || platform == model.PlatformJD || platform == model.PlatformPDD
}

func platformDisplayName(platform string) string {
	switch platform {
	case model.PlatformTaobao:
		return "淘宝/天猫"
	case model.PlatformJD:
		return "京东"
	case model.PlatformPDD:
		return "拼多多"
	default:
		return platform
	}
}

func platformLoginURL(platform string) string {
	switch platform {
	case model.PlatformTaobao:
		return "https://login.taobao.com/member/login.jhtml?redirectURL=https%3A%2F%2Fbuyertrade.taobao.com%2Ftrade%2Fitemlist%2Flist_bought_items.htm"
	case model.PlatformJD:
		return "https://passport.jd.com/new/login.aspx?ReturnUrl=https%3A%2F%2Forder.jd.com%2Fcenter%2Flist.action"
	case model.PlatformPDD:
		return "https://mobile.yangkeduo.com/login.html"
	default:
		return "about:blank"
	}
}

func platformOrderURL(platform string) string {
	switch platform {
	case model.PlatformTaobao:
		return taobaoOrdersURL
	case model.PlatformJD:
		return jdOrdersURL
	case model.PlatformPDD:
		return pddOrdersURL
	default:
		return "about:blank"
	}
}

func platformOrigins(platform string) []string {
	switch platform {
	case model.PlatformPDD:
		return []string{"https://mobile.yangkeduo.com"}
	case model.PlatformTaobao:
		return []string{"https://login.taobao.com", "https://buyertrade.taobao.com"}
	case model.PlatformJD:
		return []string{"https://passport.jd.com", "https://order.jd.com"}
	default:
		return nil
	}
}

func isPlatformLoggedIn(ctx context.Context, page *rod.Page, platform string) (bool, error) {
	urlStr, bodyText, err := inspectPageState(ctx, page)
	if err != nil {
		return false, err
	}
	if urlStr == "" || urlStr == "about:blank" {
		return false, nil
	}
	parsed, err := url.Parse(urlStr)
	if err != nil {
		return false, nil
	}
	host := strings.ToLower(parsed.Hostname())
	pathLower := strings.ToLower(parsed.Path)

	hasAnyCookie := func(names ...string) (bool, error) {
		cookies, err := page.Context(ctx).Timeout(2 * time.Second).Cookies(nil)
		if err != nil {
			if isTargetClosedError(err) {
				return false, err
			}
			return false, nil
		}
		for _, c := range cookies {
			for _, want := range names {
				if c.Name == want && strings.TrimSpace(c.Value) != "" {
					return true, nil
				}
			}
		}
		return false, nil
	}

	switch platform {
	case model.PlatformTaobao:
		if blocked, _ := isTaobaoBlocked(urlStr, bodyText); blocked {
			return false, nil
		}
		if host != "buyertrade.taobao.com" && !strings.Contains(pathLower, "list_bought_items") {
			return false, nil
		}
		return hasAnyCookie("cookie2", "_tb_token_", "sgcookie", "unb")
	case model.PlatformJD:
		if blocked, _ := isJDBlocked(urlStr, bodyText); blocked {
			return false, nil
		}
		if host != "order.jd.com" {
			return false, nil
		}
		return hasAnyCookie("pt_key", "thor", "pin", "unick")
	case model.PlatformPDD:
		if blocked, _ := isPDDBlocked(urlStr, bodyText); blocked {
			return false, nil
		}
		if host != "mobile.yangkeduo.com" || strings.Contains(pathLower, "login") {
			return false, nil
		}
		return hasAnyCookie("PDDAccessToken")
	default:
		return false, nil
	}
}

func inspectPageState(ctx context.Context, page *rod.Page) (urlStr string, bodyText string, err error) {
	info, infoErr := page.Context(ctx).Timeout(3 * time.Second).Info()
	if infoErr != nil {
		if isTargetClosedError(infoErr) {
			return "", "", fmt.Errorf("%w: %v", ErrBrowserClosed, infoErr)
		}
		if ctx != nil && ctx.Err() != nil {
			return "", "", ctx.Err()
		}
	} else if info != nil {
		urlStr = info.URL
	}
	res, evalErr := page.Context(ctx).Timeout(3 * time.Second).Eval(`() => (document.body && document.body.innerText) ? document.body.innerText.slice(0, 4000) : ""`)
	if evalErr != nil {
		if isTargetClosedError(evalErr) {
			return "", "", fmt.Errorf("%w: %v", ErrBrowserClosed, evalErr)
		}
		if ctx != nil && ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if infoErr != nil {
			return "", "", evalErr
		}
	} else if res != nil {
		bodyText = res.Value.Str()
	}
	return urlStr, bodyText, nil
}

// waitForManualAuth pauses scraping and emits a progress notification when a login screen or
// human verification / CAPTCHA challenge is detected, allowing the user to complete it directly
// in the visible browser window.
func (m *SyncManager) waitForManualAuth(
	ctx context.Context,
	page *rod.Page,
	platform string,
	headless bool,
	isBlocked func(urlStr, bodyText string) (bool, string),
) error {
	urlStr, bodyText, err := inspectPageState(ctx, page)
	if err != nil {
		if isTargetClosedError(err) || errors.Is(err, ErrBrowserClosed) {
			return ErrBrowserClosed
		}
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
	}
	blocked, reason := isBlocked(urlStr, bodyText)
	if !blocked {
		return nil
	}

	if headless {
		err := fmt.Errorf("%s 登录态已失效或需要安全验证（%s），请点击「打开验证窗口」或「扫码/换号」", platformDisplayName(platform), reason)
		m.send(model.SyncProgressEvent{
			Platform: platform,
			Stage:    "auth_required",
			Message:  err.Error(),
			Error:    err.Error(),
		})
		return err
	}

	m.send(model.SyncProgressEvent{
		Platform: platform,
		Stage:    "auth_required",
		Message:  fmt.Sprintf("%s 检测到%s，请在浏览器窗口中手动完成，完成后将自动继续...", platformDisplayName(platform), reason),
	})

	waitCtx, cancel := context.WithTimeout(ctx, loginWaitTimeout)
	defer cancel()

	var browser *rod.Browser
	if page != nil {
		browser = page.Browser()
	}
	watchCtx, windowClosed, stopWatch := watchPageClosed(waitCtx, browser, page)
	defer stopWatch()

	ticker := time.NewTicker(authPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-watchCtx.Done():
			if windowClosed.Load() {
				return ErrBrowserClosed
			}
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("%s 等待人工验证/登录超时", platformDisplayName(platform))
			}
			return waitCtx.Err()
		case <-ticker.C:
			u, b, inspectErr := inspectPageState(watchCtx, page)
			if inspectErr != nil {
				if isTargetClosedError(inspectErr) || errors.Is(inspectErr, ErrBrowserClosed) {
					return ErrBrowserClosed
				}
				continue
			}
			stillBlocked, _ := isBlocked(u, b)
			if !stillBlocked {
				// Give page a brief moment to finish redirecting/rendering after verification.
				_ = humanDelay(watchCtx, 800, 1200)
				return nil
			}
		}
	}
}

// networkCollector intercepts matching CDP network response bodies via NetworkResponseReceived +
// NetworkLoadingFinished + NetworkGetResponseBody.
type networkCollector struct {
	ch     chan []byte
	cancel context.CancelFunc
}

func startNetworkCollector(ctx context.Context, page *rod.Page, matchURL func(string) bool) (*networkCollector, error) {
	if err := (proto.NetworkEnable{}).Call(page); err != nil {
		return nil, fmt.Errorf("enable CDP network: %w", err)
	}

	eventCtx, cancel := context.WithCancel(ctx)
	ch := make(chan []byte, 64)

	var (
		mu      sync.Mutex
		pending = make(map[proto.NetworkRequestID]string)
	)

	wait := page.Context(eventCtx).EachEvent(
		func(e *proto.NetworkResponseReceived) {
			if e == nil || e.Response == nil {
				return
			}
			if e.Response.Status < 200 || e.Response.Status >= 300 {
				return
			}
			if e.Type == proto.NetworkResourceTypeDocument || strings.Contains(strings.ToLower(e.Response.MIMEType), "text/html") {
				return
			}
			if matchURL(e.Response.URL) {
				mu.Lock()
				pending[e.RequestID] = e.Response.URL
				mu.Unlock()
			}
		},
		func(e *proto.NetworkLoadingFinished) {
			if e == nil {
				return
			}
			mu.Lock()
			_, ok := pending[e.RequestID]
			if ok {
				delete(pending, e.RequestID)
			}
			mu.Unlock()
			if !ok {
				return
			}

			reqID := e.RequestID
			go func() {
				bodyRes, err := (proto.NetworkGetResponseBody{RequestID: reqID}).Call(page.Context(eventCtx))
				if err != nil || bodyRes == nil || bodyRes.Body == "" {
					return
				}
				var raw []byte
				if bodyRes.Base64Encoded {
					decoded, decErr := base64.StdEncoding.DecodeString(bodyRes.Body)
					if decErr != nil {
						return
					}
					raw = decoded
				} else {
					raw = []byte(bodyRes.Body)
				}
				select {
				case ch <- raw:
				case <-eventCtx.Done():
				}
			}()
		},
		func(e *proto.NetworkLoadingFailed) {
			if e == nil {
				return
			}
			mu.Lock()
			delete(pending, e.RequestID)
			mu.Unlock()
		},
	)
	go wait()

	return &networkCollector{
		ch:     ch,
		cancel: cancel,
	}, nil
}

func (c *networkCollector) drain(timeout time.Duration) [][]byte {
	return c.waitBatch(context.Background(), timeout, 200*time.Millisecond)
}

// waitBatch waits up to firstTimeout for the first matching CDP response, then collects any
// immediate trailing responses for settleTimeout and returns immediately without fixed sleeps.
func (c *networkCollector) waitBatch(ctx context.Context, firstTimeout, settleTimeout time.Duration) [][]byte {
	if ctx == nil {
		ctx = context.Background()
	}
	var payloads [][]byte

	firstTimer := time.NewTimer(firstTimeout)
	defer firstTimer.Stop()

	select {
	case raw := <-c.ch:
		payloads = append(payloads, raw)
	case <-firstTimer.C:
		return payloads
	case <-ctx.Done():
		return payloads
	}

	settleTimer := time.NewTimer(settleTimeout)
	defer settleTimer.Stop()

	for {
		select {
		case raw := <-c.ch:
			payloads = append(payloads, raw)
			if !settleTimer.Stop() {
				select {
				case <-settleTimer.C:
				default:
				}
			}
			settleTimer.Reset(settleTimeout)
		case <-settleTimer.C:
			return payloads
		case <-ctx.Done():
			return payloads
		}
	}
}

// reset clears any buffered stale responses before triggering a new page navigation/click.
func (c *networkCollector) reset() {
	for {
		select {
		case <-c.ch:
		default:
			return
		}
	}
}

// drainBuffered returns any already-buffered responses without blocking.
func (c *networkCollector) drainBuffered() [][]byte {
	var out [][]byte
	for {
		select {
		case raw := <-c.ch:
			out = append(out, raw)
		default:
			return out
		}
	}
}

// waitForParsedPayloads drains c.ch until parseFn returns items or confirms a valid API response
// (e.g. an empty orders list), then collects any trailing burst for 150ms and returns immediately.
func waitForParsedPayloads(
	ctx context.Context,
	c *networkCollector,
	timeout time.Duration,
	parseFn func([]byte) ([]model.OrderItem, bool),
) ([][]byte, []model.OrderItem, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	var (
		raws     [][]byte
		allItems []model.OrderItem
		apiValid bool
	)

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		select {
		case raw := <-c.ch:
			raws = append(raws, raw)
			if items, ok := parseFn(raw); ok {
				apiValid = true
				if len(items) > 0 {
					allItems = append(allItems, items...)
				}
			}
			if len(allItems) > 0 || apiValid {
				// Briefly collect any trailing burst (150ms) and return immediately.
				burst := time.NewTimer(150 * time.Millisecond)
				for {
					select {
					case extra := <-c.ch:
						raws = append(raws, extra)
						if items, ok := parseFn(extra); ok {
							apiValid = true
							if len(items) > 0 {
								allItems = append(allItems, items...)
							}
						}
					case <-burst.C:
						return raws, allItems, apiValid
					case <-ctx.Done():
						burst.Stop()
						return raws, allItems, apiValid
					}
				}
			}
		case <-timer.C:
			return raws, allItems, apiValid
		case <-ctx.Done():
			return raws, allItems, apiValid
		}
	}
}

func (c *networkCollector) close() {
	if c != nil && c.cancel != nil {
		c.cancel()
	}
}

func humanDelay(ctx context.Context, minMs, maxMs int) error {
	if maxMs < minMs {
		maxMs = minMs
	}
	delay := time.Duration(minMs+rand.Intn(maxMs-minMs+1)) * time.Millisecond
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// allOrdersExist returns true when items is non-empty, hasOrder is provided, and every distinct
// OrderID in items is already stored locally.
func allOrdersExist(platform string, items []model.OrderItem, hasOrder HasOrderFunc) (bool, error) {
	if hasOrder == nil || len(items) == 0 {
		return false, nil
	}
	seen := make(map[string]struct{})
	for _, it := range items {
		if it.OrderID == "" {
			continue
		}
		if _, checked := seen[it.OrderID]; checked {
			continue
		}
		seen[it.OrderID] = struct{}{}
		exists, err := hasOrder(platform, it.OrderID)
		if err != nil {
			return false, err
		}
		if !exists {
			return false, nil
		}
	}
	return len(seen) > 0, nil
}

func normalizeURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "//") {
		return "https:" + s
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return s
	}
	return s
}

var (
	pricePattern = regexp.MustCompile(`-?\d+(?:,\d{3})*(?:\.\d+)?`)
	intPattern   = regexp.MustCompile(`\d+`)
)

func parsePrice(raw string) float64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	match := pricePattern.FindString(s)
	if match == "" {
		return 0
	}
	match = strings.ReplaceAll(match, ",", "")
	v, err := strconv.ParseFloat(match, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func parseQuantity(raw string) int {
	match := intPattern.FindString(strings.TrimSpace(raw))
	if match == "" {
		return 1
	}
	n, err := strconv.Atoi(match)
	if err != nil || n <= 0 {
		return 1
	}
	return n
}

func roundCurrency(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func stampAndDedupe(platform string, items []model.OrderItem) []model.OrderItem {
	now := time.Now().Format("2006-01-02 15:04:05")
	out := make([]model.OrderItem, 0, len(items))
	seen := make(map[string]struct{}, len(items))

	for _, it := range items {
		if it.OrderID == "" {
			continue
		}
		if it.Platform == "" {
			it.Platform = platform
		}
		if it.Quantity <= 0 {
			it.Quantity = 1
		}
		if it.SyncedAt == "" {
			it.SyncedAt = now
		}
		key := fmt.Sprintf("%s#%d", it.OrderID, it.ItemIndex)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, it)
	}
	return out
}

func trimJSONP(raw []byte) []byte {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return raw
	}
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		return []byte(s[start : end+1])
	}
	return raw
}
