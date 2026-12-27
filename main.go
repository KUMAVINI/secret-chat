// Secret Chat lets two people talk through their own small VPN. One of them
// opens a room on their PC, the other comes in with a one-time invite code.
package main

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"secretchat/internal/desktop"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"github.com/wailsapp/go-webview2/webviewloader"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/logger"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	win "golang.org/x/sys/windows"
)

const (
	title      = "비밀채팅"
	tempPrefix = "secretchat-" // of every folder the app makes in %TEMP%
)

//go:embed frontend
var files embed.FS

func main() {
	if err := run(); err != nil {
		text, _ := win.UTF16PtrFromString("시작하지 못했습니다.\n\n" + err.Error())
		caption, _ := win.UTF16PtrFromString(title)
		win.MessageBox(0, text, caption, win.MB_ICONERROR)
		os.Exit(1)
	}
}

func run() error {
	set, err := loadSettings()
	if err != nil {
		return err
	}
	frontend, err := fs.Sub(files, "frontend")
	if err != nil {
		return err
	}
	// If there is no WebView2 at all, Wails offers to install it.
	have, _ := webviewloader.GetAvailableCoreWebView2BrowserVersionString("")
	if older, err := webviewloader.CompareBrowserVersions(have, edge.MinVersion); have != "" && err == nil && older < 0 {
		return errors.New("Microsoft WebView2가 오래되어 대화를 안전하게 표시할 수 없습니다. WebView2를 업데이트한 뒤 다시 실행해 주세요.")
	}
	removeLeftovers()

	// The window is a browser view, and browsers keep a folder of data. Ours
	// is new for every start and deleted at the end.
	data, err := os.MkdirTemp("", tempPrefix+"window-")
	if err != nil {
		return err
	}
	defer removeWhenFree(data)

	app := newApp(set.vault)
	app.control, app.apiBase = set.control, set.apiBase
	return wails.Run(&options.App{
		Title:            title,
		Width:            440,
		Height:           720,
		MinWidth:         360,
		MinHeight:        560,
		BackgroundColour: options.NewRGB(17, 22, 26),
		AssetServer:      &assetserver.Options{Assets: frontend},
		Bind:             []any{app},
		OnStartup: func(ctx context.Context) {
			app.emit = func(event string, data any) { runtime.EventsEmit(ctx, event, data) }
			app.openURL = func(url string) { runtime.BrowserOpenURL(ctx, url) }
			app.flash = func() { desktop.Flash() }
			app.copySecret = desktop.CopySecret
			set.started(ctx)
		},
		OnShutdown:         func(context.Context) { app.shutdown() },
		LogLevelProduction: logger.ERROR,
		Windows: &windows.Options{
			// Keeps the window out of screenshots, recordings and Recall.
			ContentProtection:   set.hideFromCapture,
			WebviewUserDataPath: data,
			Theme:               windows.SystemDefault,
			Messages: &windows.Messages{
				InstallationRequired: "이 앱에는 Microsoft WebView2가 필요합니다. 확인을 누르면 내려받아 설치합니다. 설치하는 동안 창이 보이지 않으니 잠시 기다려 주세요.",
				UpdateRequired:       "Microsoft WebView2를 업데이트해야 합니다. 확인을 누르면 내려받아 설치합니다. 잠시 기다려 주세요.",
				MissingRequirements:  "필요한 프로그램이 없습니다",
				Webview2NotInstalled: "WebView2가 설치되어 있지 않습니다",
				Error:                "오류",
				FailedToInstall:      "WebView2를 설치하지 못했습니다. 다시 시도해 주세요.",
				DownloadPage:         "이 앱에는 Microsoft WebView2가 필요합니다. 확인을 누르면 내려받는 페이지를 엽니다. 최소 버전: ",
				PressOKToInstall:     "확인을 누르면 설치합니다.",
				ContactAdmin:         "이 앱에는 Microsoft WebView2가 필요합니다. PC 관리자에게 문의해 주세요.",
				InvalidFixedWebview2: "WebView2 폴더가 올바르지 않습니다.",
				WebView2ProcessCrash: "화면을 표시하는 WebView2가 멈췄습니다. 앱을 다시 실행해 주세요.",
			},
		},
	})
}

// removeWhenFree deletes the window's data. The browser processes behind the
// window need a moment to let go of it.
func removeWhenFree(dir string) {
	for range 50 {
		if os.RemoveAll(dir) == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// removeLeftovers deletes what earlier runs could not, for example because the
// PC was switched off. A folder that another window is using cannot be renamed
// and stays.
func removeLeftovers() {
	dirs, _ := filepath.Glob(filepath.Join(os.TempDir(), tempPrefix+"*"))
	for _, d := range dirs {
		fi, err := os.Stat(d)
		if err != nil || !fi.IsDir() || time.Since(fi.ModTime()) < 24*time.Hour {
			continue
		}
		if old := d + ".old"; os.Rename(d, old) == nil {
			os.RemoveAll(old)
		}
	}
}
