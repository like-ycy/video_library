package main

import (
	"errors"
	"path/filepath"

	wr "github.com/wailsapp/wails/v2/pkg/runtime"

	"videolib/internal/config"
	"videolib/internal/updatecore"
	"videolib/internal/version"
)

func (a *App) initUpdates() {
	base, _ := config.Dir()
	dir := filepath.Join(base, "updates")
	recoveryErr := updatecore.Recover(dir)
	a.Updates = updatecore.New(updatecore.Options{Project: "video_library", Repo: "like-ycy/video_library", Version: version.Version, PublicKey: "g8sly1PHoWUU0ObV82lEL72vwEFKAQVqs2AgQVJKA8o=", DataDir: dir, AppName: "VideoLib", ExeName: "VideoLib",
		Reserve: func(ids []string) (func(), error) {
			a.scrapeMu.Lock()
			defer a.scrapeMu.Unlock()
			if a.scraping || a.importing > 0 || len(a.installs) > 0 {
				return nil, errors.New("正在刮削或导入，请等待任务结束")
			}
			if a.updateReserved {
				return nil, errors.New("正在更新")
			}
			a.updateReserved = true
			return func() { a.scrapeMu.Lock(); a.updateReserved = false; a.scrapeMu.Unlock() }, nil
		},
		Quit: func() { wr.Quit(a.ctx) }, PickFile: func() (string, error) {
			return wr.OpenFileDialog(a.ctx, wr.OpenDialogOptions{Title: "选择可执行文件"})
		}, ToolNames: []string{"ffprobe"}, ReadTools: func() map[string]string {
			a.mu.Lock()
			defer a.mu.Unlock()
			return map[string]string{"ffprobe": a.cfg.FFprobePath}
		}, SaveTools: func(values map[string]string) error {
			a.scrapeMu.Lock()
			defer a.scrapeMu.Unlock()
			if a.importing > 0 {
				return errors.New("导入进行中，请结束后保存工具路径")
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			cfg := a.cfg
			cfg.FFprobePath = values["ffprobe"]
			if err := cfg.Save(); err != nil {
				return err
			}
			a.cfg = cfg
			a.resolveFFprobe()
			return nil
		},
		Components: []updatecore.Component{{ID: "scraper", Label: "Python 刮削器", Binary: "scraper", Protocol: 1, VersionArgs: []string{"version"}}}, Locate: func(id string) updatecore.Local {
			a.mu.Lock()
			p, src := a.resolveScraperLocked()
			a.mu.Unlock()
			v := a.Updates.Managed(id)
			if v.Path == p && p != "" {
				return v
			}
			return updatecore.Local{Path: p, Source: src, Managed: src == "bundled" || src == "component"}
		}, Changed: func(id, p string) error {
			a.rebuildRunner()
			a.invalidateHealth()
			a.emit("component:done", map[string]string{"name": id, "version": a.Updates.Managed(id).Version, "path": p})
			return nil
		}, LegacyMirror: a.cfg.ComponentMirror,
	})
	if recoveryErr != nil {
		a.Updates.ReportRecoveryError(recoveryErr.Error())
	}
}
