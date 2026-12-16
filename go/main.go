package main

import (
	"embed"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"

	"videolib/internal/media"
	"videolib/internal/updatecore"
	"videolib/internal/version"
)

// 仅嵌入 Vite 构建产物，避免分发源码和 node_modules。
//
//go:embed all:frontend/dist
var embeddedFrontend embed.FS

func main() {
	if updatecore.RunHelper() {
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println(version.Version)
		return
	}
	app, err := NewApp()
	if err != nil {
		log.Fatalf("初始化失败：%v", err)
	}
	defer app.Close()

	frontend, err := fs.Sub(embeddedFrontend, "frontend/dist")
	if err != nil {
		log.Fatalf("加载前端资源：%v", err)
	}

	// v3 的 AssetOptions 只有一个 Handler 入口（不再有 v2 的「先 Assets 再 Handler」回退）。
	// /media/ 与 /art/ 交给 media.Handler，其余请求交给前端资源服务（内含 dev server 代理）。
	assets := application.AssetFileServerFS(frontend)
	libraryMedia := media.New(app.ResolveLibraryRoot)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, media.VideoPrefix) || strings.HasPrefix(r.URL.Path, media.ArtPrefix) {
			libraryMedia.ServeHTTP(w, r)
			return
		}
		assets.ServeHTTP(w, r)
	})

	desktop := application.New(application.Options{
		Name:        "视频库",
		Description: "本地视频库：刮削元数据 + 浏览观看",
		Services: []application.Service{
			application.NewService(app),
			application.NewService(app.Updates),
		},
		Assets: application.AssetOptions{
			Handler: handler,
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
		// v3 默认丢弃生产日志；保留降级路径的 warning，便于排查配置读取等问题。
		Logger: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
	})

	windowOptions := application.WebviewWindowOptions{
		Title:            "视频库",
		Width:            1440,
		Height:           920,
		MinWidth:         1024,
		MinHeight:        680,
		URL:              "/",
		BackgroundColour: application.NewRGB(20, 18, 29),
	}

	// macOS：用系统原生红绿灯（透明标题栏 + 内容铺满），避免无边框自绘按钮。
	// Windows/Linux：无边框，关闭/最小化/最大化由前端调用 Wails runtime。
	if runtime.GOOS == "darwin" {
		windowOptions.Mac = application.MacWindow{
			TitleBar: application.MacTitleBarHiddenInset,
		}
	} else {
		windowOptions.Frameless = true
	}
	desktop.Window.NewWithOptions(windowOptions)

	if err := desktop.Run(); err != nil {
		log.Fatalf("应用退出：%v", err)
	}
}
