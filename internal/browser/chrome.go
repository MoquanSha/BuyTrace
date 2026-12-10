package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/devices"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

const (
	desktopUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/135.0.0.0 Safari/537.36"
	mobileUserAgent  = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"
	stealthScript    = `(() => {
		Object.defineProperty(navigator, 'webdriver', { get: () => undefined });
		Object.defineProperty(navigator, 'languages', { get: () => ['zh-CN', 'zh', 'en'] });
		if (!window.chrome) {
			window.chrome = { runtime: {} };
		}
	})();`
)

var mobileDevice = devices.Device{
	Title:          "iPhone 14",
	Capabilities:   []string{"touch", "mobile"},
	UserAgent:      mobileUserAgent,
	AcceptLanguage: "zh-CN,zh;q=0.9",
	Screen: devices.Screen{
		DevicePixelRatio: 2,
		Horizontal: devices.ScreenSize{
			Width:  844,
			Height: 390,
		},
		Vertical: devices.ScreenSize{
			Width:  390,
			Height: 844,
		},
	},
}

// ErrChromeNotFound is returned when no local Chrome, Edge, or Chromium binary is detected.
var ErrChromeNotFound = errors.New("未找到本地 Chrome / Edge / Chromium 浏览器，请先安装 Google Chrome 或 Microsoft Edge")

// FindSystemChrome locates an installed Chrome, Edge, or Chromium executable on the host OS.
// It strictly searches local installations and never downloads Chromium.
func FindSystemChrome() (string, error) {
	if envPath := strings.TrimSpace(os.Getenv("BUYTRACE_CHROME_PATH")); envPath != "" {
		if isExecutableFile(envPath) {
			return envPath, nil
		}
	}

	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		home, _ := os.UserHomeDir()
		candidates = append(candidates,
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Google Chrome Canary.app/Contents/MacOS/Google Chrome Canary",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
		)
		if home != "" {
			candidates = append(candidates,
				filepath.Join(home, "Applications/Google Chrome.app/Contents/MacOS/Google Chrome"),
				filepath.Join(home, "Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"),
				filepath.Join(home, "Applications/Chromium.app/Contents/MacOS/Chromium"),
			)
		}
	case "windows":
		progFiles := os.Getenv("ProgramFiles")
		progFilesX86 := os.Getenv("ProgramFiles(x86)")
		localAppData := os.Getenv("LocalAppData")
		for _, base := range []string{progFiles, progFilesX86, localAppData} {
			if base == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(base, `Google\Chrome\Application\chrome.exe`),
				filepath.Join(base, `Microsoft\Edge\Application\msedge.exe`),
				filepath.Join(base, `Chromium\Application\chrome.exe`),
			)
		}
	default:
		candidates = append(candidates,
			"/usr/bin/google-chrome",
			"/usr/bin/google-chrome-stable",
			"/usr/bin/microsoft-edge",
			"/usr/bin/microsoft-edge-stable",
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/snap/bin/chromium",
		)
	}

	for _, p := range candidates {
		if isExecutableFile(p) {
			return p, nil
		}
	}

	for _, name := range []string{
		"google-chrome",
		"google-chrome-stable",
		"microsoft-edge",
		"microsoft-edge-stable",
		"chromium",
		"chromium-browser",
		"chrome",
	} {
		if p, err := exec.LookPath(name); err == nil && isExecutableFile(p) {
			return p, nil
		}
	}

	return "", ErrChromeNotFound
}

func isExecutableFile(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

// LaunchBrowser launches the system Chrome/Edge browser using a persistent user profile directory
// and stealth flags. It returns a connected *rod.Browser and an idempotent cleanup function that
// closes the browser and terminates the process cleanly without deleting the profile directory.
func LaunchBrowser(ctx context.Context, profileDir string, headless bool, mobile bool) (*rod.Browser, func(), error) {
	chromePath, err := FindSystemChrome()
	if err != nil {
		return nil, nil, err
	}

	if profileDir != "" {
		if err := os.MkdirAll(profileDir, 0o755); err != nil {
			return nil, nil, fmt.Errorf("create browser profile dir: %w", err)
		}
	}

	l := launcher.New().
		Bin(chromePath).
		UserDataDir(profileDir).
		HeadlessNew(headless).
		Leakless(false).
		Delete("enable-automation").
		Set("disable-blink-features", "AutomationControlled").
		Set("lang", "zh-CN").
		Set("no-first-run").
		Set("no-default-browser-check")

	if mobile {
		l = l.
			Set("window-size", "430,900").
			Set("user-agent", mobileUserAgent)
	} else {
		l = l.
			Set("window-size", "1280,860")
	}

	controlURL, err := l.Launch()
	if err != nil {
		l.Kill()
		return nil, nil, fmt.Errorf("launch browser: %w", err)
	}

	baseBrowser := rod.New().ControlURL(controlURL)
	if err := baseBrowser.Connect(); err != nil {
		l.Kill()
		return nil, nil, fmt.Errorf("connect browser: %w", err)
	}

	if mobile {
		baseBrowser.DefaultDevice(mobileDevice)
	} else {
		baseBrowser.NoDefaultDevice()
	}

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := baseBrowser.Context(closeCtx).Close(); err != nil {
				l.Kill()
				return
			}
			// Allow Chrome to finish flushing its Cookies SQLite WAL cleanly on exit.
			time.Sleep(400 * time.Millisecond)
		})
	}

	if ctx != nil {
		return baseBrowser.Context(ctx), cleanup, nil
	}
	return baseBrowser, cleanup, nil
}

// newStealthPage opens a new tab with webdriver stealth overrides and mobile emulation when enabled.
func newStealthPage(ctx context.Context, b *rod.Browser, mobile bool) (*rod.Page, error) {
	page, err := b.Context(ctx).Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		return nil, fmt.Errorf("open browser page: %w", err)
	}

	if _, err := page.EvalOnNewDocument(stealthScript); err != nil {
		return nil, fmt.Errorf("inject stealth script: %w", err)
	}

	if mobile {
		if err := (proto.EmulationSetDeviceMetricsOverride{
			Width:             390,
			Height:            844,
			DeviceScaleFactor: 2,
			Mobile:            true,
		}).Call(page); err != nil {
			return nil, fmt.Errorf("set mobile viewport: %w", err)
		}
		if err := (proto.NetworkSetUserAgentOverride{
			UserAgent:      mobileUserAgent,
			AcceptLanguage: "zh-CN,zh;q=0.9",
		}).Call(page); err != nil {
			return nil, fmt.Errorf("set mobile user-agent: %w", err)
		}
	} else {
		ua := resolveDesktopUserAgent(ctx, b)
		if err := (proto.NetworkSetUserAgentOverride{
			UserAgent:      ua,
			AcceptLanguage: "zh-CN,zh;q=0.9",
		}).Call(page); err != nil {
			return nil, fmt.Errorf("set desktop user-agent: %w", err)
		}
	}

	return page, nil
}

func resolveDesktopUserAgent(ctx context.Context, b *rod.Browser) string {
	if b != nil {
		verCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if ver, err := (proto.BrowserGetVersion{}).Call(b.Context(verCtx)); err == nil && ver != nil {
			if ua := normalizeDesktopUserAgent(ver.UserAgent); ua != "" {
				return ua
			}
		}
	}
	return desktopUserAgent
}

func normalizeDesktopUserAgent(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return strings.ReplaceAll(trimmed, "HeadlessChrome/", "Chrome/")
}

// blockHeavyResources blocks images, fonts, media, and telemetry scripts during headless sync
// so pages load and paginate much faster. Never call this during interactive LoginPlatform.
func blockHeavyResources(page *rod.Page) {
	_ = (proto.NetworkEnable{}).Call(page)
	_ = (proto.NetworkSetBlockedURLs{
		Urls: []string{
			"*.png", "*.jpg", "*.jpeg", "*.gif", "*.webp", "*.avif", "*.svg", "*.ico",
			"*.woff", "*.woff2", "*.ttf", "*.eot", "*.otf",
			"*.mp4", "*.webm", "*.mp3",
			"*g.alicdn.com/alilog*",
			"*apm-a.pinduoduo.com*",
			"*cactus.jd.com*",
			"*h5speed.m.jd.com*",
		},
	}).Call(page)
}
