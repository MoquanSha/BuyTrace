package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"buytrace/internal/browser"
	"buytrace/internal/db"
	"buytrace/internal/imgcache"
	buyio "buytrace/internal/io"
	"buytrace/internal/model"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// App is the main Wails application struct bound to the frontend.
type App struct {
	ctx        context.Context
	dataDir    string
	dbPath     string
	cacheDir   string
	profileDir string

	store      *db.Store
	imgHandler *imgcache.Handler
	syncMgr    *browser.SyncManager
	assets     fs.FS

	mobileMu   sync.Mutex
	mobileSrv  *http.Server
	mobileInfo model.MobileServerInfo
}

// NewApp creates a new App instance with the embedded frontend assets.
func NewApp(assets fs.FS) *App {
	return &App{
		assets: assets,
	}
}

func resolveDataDir() (string, error) {
	if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
		return filepath.Join(cfgDir, "BuyTrace"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".buytrace"), nil
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx

	dataDir, err := resolveDataDir()
	if err != nil {
		dataDir = filepath.Join(".", ".buytrace-data")
	}
	a.dataDir = dataDir
	a.dbPath = filepath.Join(dataDir, "buytrace.db")
	a.cacheDir = filepath.Join(dataDir, "imgcache")
	a.profileDir = filepath.Join(dataDir, "profiles")

	_ = os.MkdirAll(a.dataDir, 0o755)
	_ = os.MkdirAll(a.cacheDir, 0o755)
	_ = os.MkdirAll(a.profileDir, 0o755)

	store, err := db.Open(a.dbPath)
	if err != nil {
		wailsruntime.LogErrorf(ctx, "open sqlite db failed: %v", err)
	} else {
		a.store = store
	}

	a.imgHandler = imgcache.NewHandler(a.cacheDir)
	a.syncMgr = browser.NewSyncManager(a.profileDir, a.emitSyncProgress)
	if a.store != nil {
		a.syncMgr.SetStatusUpdater(a.store.UpdateOrderItemStatus)
		a.syncMgr.SetLogisticsUpdater(a.store.UpdateOrderLogistics)
	}
}

func (a *App) shutdown(ctx context.Context) {
	_ = a.StopMobileServer()
	if a.syncMgr != nil {
		a.syncMgr.Cancel()
	}
	if a.store != nil {
		_ = a.store.Close()
	}
}

func (a *App) emitSyncProgress(ev model.SyncProgressEvent) {
	if a.ctx != nil {
		wailsruntime.EventsEmit(a.ctx, "sync:progress", ev)
	}
}

func (a *App) requireStore() (*db.Store, error) {
	if a.store == nil {
		return nil, errors.New("database is not initialized")
	}
	return a.store, nil
}

// SearchOrders queries orders using hybrid FTS5 / LIKE search.
func (a *App) SearchOrders(filter model.SearchFilter) (model.SearchResult, error) {
	store, err := a.requireStore()
	if err != nil {
		return model.SearchResult{}, err
	}
	return store.SearchOrders(filter)
}

// GetDashboardStats returns aggregated order and spend statistics.
func (a *App) GetDashboardStats() (model.DashboardStats, error) {
	store, err := a.requireStore()
	if err != nil {
		return model.DashboardStats{}, err
	}
	return store.GetDashboardStats()
}

// GetAccountStatuses returns login profile and sync status for all platforms.
func (a *App) GetAccountStatuses() ([]model.AccountStatus, error) {
	store, err := a.requireStore()
	if err != nil {
		return nil, err
	}
	return store.GetAccountStatuses(a.profileDir)
}

// LoginPlatform opens a visible browser window for QR/manual login on platform.
func (a *App) LoginPlatform(platform string) error {
	store, err := a.requireStore()
	if err != nil {
		return err
	}
	if a.syncMgr == nil {
		return errors.New("sync manager is not initialized")
	}

	if err := a.syncMgr.LoginPlatform(a.ctx, platform); err != nil {
		_ = store.UpdateSyncMeta(platform, "error", err.Error())
		return err
	}
	_ = store.UpdateSyncMeta(platform, "logged_in", "登录成功")
	return nil
}

// SyncPlatform synchronizes orders for a single platform.
func (a *App) SyncPlatform(platform string, opts model.SyncOptions) error {
	store, err := a.requireStore()
	if err != nil {
		return err
	}
	if a.syncMgr == nil {
		return errors.New("sync manager is not initialized")
	}

	inserted, updated, err := a.syncMgr.SyncPlatform(
		a.ctx,
		platform,
		opts,
		store.HasOrder,
		store.UpsertOrders,
	)
	if err != nil {
		status := "error"
		if errors.Is(err, context.Canceled) {
			status = "cancelled"
		}
		_ = store.UpdateSyncMeta(platform, status, err.Error())
		return err
	}

	status := "success"
	msg := fmt.Sprintf("新增 %d 条，更新 %d 条", inserted, updated)
	if platform == model.PlatformPDD && inserted == 0 && updated == 0 {
		if existingCount, countErr := store.CountPlatformOrders(platform); countErr == nil && existingCount == 0 {
			status = "empty_account"
			msg = "当前账号暂无订单（若平时用微信下单，请点击「扫码/换号」选择微信登录）"
		}
	}
	_ = store.UpdateSyncMeta(platform, status, msg)
	return nil
}

// SyncAll synchronizes all logged-in platforms concurrently in parallel.
func (a *App) SyncAll(opts model.SyncOptions) error {
	store, err := a.requireStore()
	if err != nil {
		return err
	}

	statuses, err := store.GetAccountStatuses(a.profileDir)
	var targets []string
	if err == nil {
		for _, st := range statuses {
			if st.HasProfile {
				targets = append(targets, st.Platform)
			}
		}
	}
	if len(targets) == 0 {
		return errors.New("请先扫码登录至少一个电商平台")
	}

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []string
	)
	for _, p := range targets {
		if a.ctx != nil && a.ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(platform string) {
			defer wg.Done()
			if err := a.SyncPlatform(platform, opts); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Sprintf("%s: %v", platform, err))
				mu.Unlock()
			}
		}(p)
	}
	wg.Wait()

	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// CancelSync cancels any in-progress login or sync operation.
func (a *App) CancelSync() {
	if a.syncMgr != nil {
		a.syncMgr.Cancel()
	}
}

// ExportCSV exports all orders matching filter to a user-chosen CSV file.
func (a *App) ExportCSV(filter model.SearchFilter) (string, error) {
	store, err := a.requireStore()
	if err != nil {
		return "", err
	}

	savePath, err := wailsruntime.SaveFileDialog(a.ctx, wailsruntime.SaveDialogOptions{
		Title:           "导出订单 CSV",
		DefaultFilename: "buytrace-orders.csv",
		Filters: []wailsruntime.FileFilter{
			{DisplayName: "CSV 文件 (*.csv)", Pattern: "*.csv"},
		},
	})
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(savePath) == "" {
		return "", nil
	}

	allItems, err := store.ExportOrders(filter)
	if err != nil {
		return "", err
	}

	if err := buyio.ExportOrdersCSV(savePath, allItems); err != nil {
		return "", err
	}
	return savePath, nil
}

// ImportFile imports orders from a user-chosen JSON or CSV file into SQLite.
func (a *App) ImportFile() (int, error) {
	store, err := a.requireStore()
	if err != nil {
		return 0, err
	}

	openPath, err := wailsruntime.OpenFileDialog(a.ctx, wailsruntime.OpenDialogOptions{
		Title: "导入账单 / CSV / JSON",
		Filters: []wailsruntime.FileFilter{
			{DisplayName: "订单文件 (*.csv, *.json)", Pattern: "*.csv;*.json"},
		},
	})
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(openPath) == "" {
		return 0, nil
	}

	items, err := buyio.ImportOrdersFile(openPath)
	if err != nil {
		return 0, err
	}
	inserted, updated, err := store.UpsertOrders(items)
	if err != nil {
		return 0, err
	}
	return inserted + updated, nil
}

// SeedDemoData inserts realistic Chinese sample orders for previewing the UI.
func (a *App) SeedDemoData() (int, error) {
	store, err := a.requireStore()
	if err != nil {
		return 0, err
	}
	return store.SeedDemoData()
}

// ClearDemoData removes all demo orders from the database.
func (a *App) ClearDemoData() error {
	store, err := a.requireStore()
	if err != nil {
		return err
	}
	return store.ClearDemoData()
}

// DeleteOrder deletes a single order item by ID.
func (a *App) DeleteOrder(id int64) error {
	store, err := a.requireStore()
	if err != nil {
		return err
	}
	return store.DeleteOrder(id)
}

// RestoreOrder restores a soft-deleted order item by ID.
func (a *App) RestoreOrder(id int64) error {
	store, err := a.requireStore()
	if err != nil {
		return err
	}
	return store.RestoreOrder(id)
}

// MarkOrderReceived marks an order as locally received/archived (or undoes that mark).
func (a *App) MarkOrderReceived(id int64, received bool) error {
	store, err := a.requireStore()
	if err != nil {
		return err
	}
	return store.MarkOrderReceived(id, received)
}

// MarkOrderRefunded marks an order item as locally returned/refunded (or undoes that mark).
func (a *App) MarkOrderRefunded(id int64, refunded bool) error {
	store, err := a.requireStore()
	if err != nil {
		return err
	}
	return store.MarkOrderRefunded(id, refunded)
}

// SetAddressAlias sets or updates a display alias for a shipping address fingerprint.
func (a *App) SetAddressAlias(fp string, alias string) error {
	store, err := a.requireStore()
	if err != nil {
		return err
	}
	return store.SetAddressAlias(fp, alias)
}

// GetAddressGroups returns all shipping address groups ordered by item count.
func (a *App) GetAddressGroups() ([]model.AddressGroup, error) {
	store, err := a.requireStore()
	if err != nil {
		return nil, err
	}
	return store.GetAddressGroups()
}

// OpenExternalURL opens an http/https URL in the system default browser.
func (a *App) OpenExternalURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported url scheme: %q", u.Scheme)
	}
	if a.ctx != nil {
		wailsruntime.BrowserOpenURL(a.ctx, u.String())
	}
	return nil
}

// GetSystemInfo returns local Chrome, SQLite DB, and image cache diagnostics.
func (a *App) GetSystemInfo() model.SystemInfo {
	chromePath, err := browser.FindSystemChrome()
	var cacheBytes int64
	if a.imgHandler != nil {
		cacheBytes = a.imgHandler.CacheSize()
	}
	return model.SystemInfo{
		ChromeFound: err == nil,
		ChromePath:  chromePath,
		DBPath:      a.dbPath,
		CacheBytes:  cacheBytes,
	}
}
