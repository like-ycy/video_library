package main

import (
	"errors"
	"fmt"
	"os/exec"
	"time"

	"videolib/internal/component"
	"videolib/internal/probe"
	"videolib/internal/scraper"
	"videolib/internal/toolpath"
	"videolib/internal/updatecore"
)

type componentDef struct {
	Name, Label, Binary string
	Protocol            int
	Optional            bool
}

const componentScraper = "scraper"

func componentDefs() []componentDef {
	return []componentDef{
		{Name: componentScraper, Label: "刮削器", Binary: "scraper", Protocol: scraper.ProtocolVersion},
	}
}
func findComponentDef(name string) (componentDef, bool) {
	for _, def := range componentDefs() {
		if def.Name == name {
			return def, true
		}
	}
	return componentDef{}, false
}

type ComponentDTO struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	// State 取值见 component.State.String()：missing/outdated/ready/corrupt/incompatible。
	State            string `json:"state"`
	InstalledVersion string `json:"installedVersion"`
	AvailableVersion string `json:"availableVersion"`
	Protocol         int    `json:"protocol"`
	// Size 是待下载包的字节数；0 表示清单里没有（还没拿到可用清单）。
	Size int64 `json:"size"`
	// Source 是当前实际生效的来源：config/component/bundled/dev/path/auto，
	// 空表示没有可用的可执行文件。
	Source string `json:"source"`
	// Path 是当前实际使用的可执行文件路径，空表示没有。
	Path string `json:"path"`
	// CanInstall 表示「现在点下载能成功」，依赖清单里是否有本平台的包。
	CanInstall bool `json:"canInstall"`
	// OnDemand 是用户的开关状态；关掉时界面只展示状态、不提供下载入口。
	OnDemand bool `json:"onDemand"`
	Optional bool `json:"optional"`
	// Installing 表示此刻有安装任务在跑。前端切走页面再回来时要靠它恢复
	// 「正在下载」的按钮状态 —— 只靠后续事件的话，重挂载后的界面看起来
	// 像什么都没发生，用户会再点一次下载。
	Installing bool `json:"installing"`
	// ProgressDone/ProgressTotal 是最近一次进度快照，0/0 表示还在解析清单。
	ProgressDone  int64 `json:"progressDone"`
	ProgressTotal int64 `json:"progressTotal"`
	// Message 是给人看的一句话，说明为什么不能装 / 为什么不可用。
	Message string `json:"message"`
}

// Legacy manager reads existing installations and handles explicit legacy removal.
type componentService struct{ manager *component.Manager }

func newComponentService() *componentService {
	dir, err := component.DefaultDir()
	if err != nil {
		return &componentService{}
	}
	return newComponentServiceAt(dir)
}
func newComponentServiceAt(dir string) *componentService {
	return &componentService{manager: component.New(dir)}
}
func (s *componentService) available() bool { return s != nil && s.manager != nil }
func (s *componentService) path(name string) string {
	if !s.available() {
		return ""
	}
	return s.manager.Path(name)
}
func (a *App) ListComponents() []ComponentDTO {
	out := []ComponentDTO{}
	var states []updatecore.Item
	if a.Updates != nil {
		states = a.Updates.GetState().Items
	}
	a.mu.Lock()
	enabled := a.cfg.ComponentsOnDemand
	a.mu.Unlock()
	for _, d := range componentDefs() {
		p, src := a.componentInUse(d.Name)
		v := ComponentDTO{Name: d.Name, Label: d.Label, Protocol: d.Protocol, Path: p, Source: src, OnDemand: enabled, State: "missing"}
		if p != "" {
			v.State = "ready"
		}
		for _, s := range states {
			if s.ID != d.Name {
				continue
			}
			v.InstalledVersion = s.Current
			v.AvailableVersion = s.Latest
			v.Size = s.Size
			v.Message = s.Message
			v.CanInstall = true
			v.Installing = s.State == "downloading"
			v.ProgressDone = s.Downloaded
			v.ProgressTotal = s.Size
			if s.State == "available" && p != "" {
				v.State = "outdated"
			}
			if s.State == "unavailable" {
				v.CanInstall = false
			}
		}
		out = append(out, v)
	}
	return out
}
func (a *App) InstallComponent(name string) error {
	if _, ok := findComponentDef(name); !ok {
		return fmt.Errorf("未知组件：%s", name)
	}
	if err := a.Updates.Check(); err != nil {
		return err
	}
	return a.Updates.Download([]string{name})
}
func (a *App) RemoveComponent(name string) error {
	if a.Updates != nil && a.Updates.Managed(name).Path != "" {
		return errors.New("当前组件由更新中心管理，请使用更新或外部路径配置")
	}
	if _, ok := findComponentDef(name); !ok {
		return fmt.Errorf("未知组件：%s", name)
	}
	if !a.components.available() {
		return nil
	}
	if err := a.reserveComponentChange(name, "移除"); err != nil {
		return err
	}
	defer a.releaseComponentChange(name)
	if err := a.components.manager.Remove(name); err != nil {
		return err
	}
	a.rebuildRunner()
	a.invalidateHealth()
	return nil
}
func (a *App) componentPath(name string) string { return a.components.path(name) }
func (a *App) componentInUse(name string) (string, string) {
	if name == componentScraper {
		return a.scraperSource()
	}
	return "", ""
}
func (a *App) resolveScraperPath() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	path, _ := a.resolveScraperLocked()
	return path
}

// resolveScraperLocked 定位刮削器，同时返回来源。调用方必须持有 a.mu。
//
// 顺序：显式配置 → 按需组件 → 随包 → 开发目录 → PATH。
//
// 两种布局都要认，且分发布局必须排在开发布局之前：
//
//	分发  <App>/tools/scraper/scraper.exe            ← tools/package.* 产出
//	开发  <repo>/dist/VideoLib/tools/scraper/scraper ← tools/build.* 组装后
//
// 只认开发布局是曾经的 bug：开发期仓库里恰好有一份可用产物，一切正常，
// 而 user 装好分发包后必然找不到刮削器，且报错完全指不到目录层级上。
//
// 组件排在随包之前：用户装过新版组件时，旧的内置副本不该压过它。整包用户
// （随包副本、没装过组件）不受影响，因为那时组件路径是空的。
func (a *App) resolveScraperLocked() (path, source string) {
	if a.cfg.ScraperPath == "" && a.Updates != nil {
		if v := a.Updates.Managed("scraper"); v.Path != "" {
			return v.Path, "component"
		}
	}
	if a.cfg.ScraperPath != "" {
		return a.cfg.ScraperPath, "config"
	}
	if found := a.componentPath(componentScraper); found != "" {
		return found, "component"
	}

	name := toolpath.Name("scraper")
	// 分发布局优先于开发布局：正式分发物里不该出现 dist/ 那套仓库结构，
	// 万一出现也说明那是残留，不该压过随包分发的正本。
	for _, candidate := range []struct {
		rel    []string
		source string
	}{
		{[]string{"tools", "scraper", name}, "bundled"},
		{toolpath.DevRel("tools", "scraper", name), "dev"},
	} {
		if found := toolpath.Find(candidate.rel...); found != "" {
			return found, candidate.source
		}
	}

	if found, err := exec.LookPath(name); err == nil {
		return found, "path"
	}
	return "", ""
}

// scraperSource 返回刮削器的路径与来源（外部调用，自己加锁）。
func (a *App) scraperSource() (string, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.resolveScraperLocked()
}

// scraperPath 返回当前刮削器路径，没有则空。
func (a *App) scraperPath() string {
	path, _ := a.scraperSource()
	return path
}

// resolveFFprobe 按当前配置重新定位 ffprobe 并重建 Prober，返回所用路径。
// 调用方必须持有 a.mu。
func (a *App) resolveFFprobe() string {
	path, _ := a.resolveFFprobeLocked()
	return path
}

// resolveFFprobeLocked 同 resolveFFprobe，另返回来源（component/auto）。
//
// 构造 Prober 只有这一处入口（启动、保存设置、环境诊断都走它）：
// ffprobe 的实际路径是「配置 → 组件 → 标准位置 → PATH」一次完整解析的结果，
// 直接拿 cfg.FFprobePath 构造就是第二套状态源。设置页没有 ffprobe 输入框，
// 这一项恒为空，于是用户每保存一次任意设置，PATH 里找到的那份就被丢掉，
// 诊断显示「未找到」—— 而 scraper 每次都完整解析，同一个页面上两个工具
// 的表现因此对不上。
func (a *App) resolveFFprobeLocked() (string, string) {
	p := probe.Locate(a.cfg.FFprobePath)
	if a.prober == nil || a.prober.Path() != p {
		a.prober = probe.New(p, 4)
	}
	src := "PATH"
	if a.cfg.FFprobePath != "" {
		src = "config"
	}
	return p, src
}

// ffprobeSourceLocked 返回 ffprobe 的路径与来源。调用方必须持有 a.mu。
func (a *App) ffprobeSourceLocked() (string, string) { return a.resolveFFprobeLocked() }

// refreshFFprobe 在组件变化后重新解析 ffprobe 并重建 Prober。
func (a *App) refreshFFprobe() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.resolveFFprobeLocked()
}

// invalidateHealth 让下一次 ScraperHealth 重新跑 doctor。
//
// 组件换掉之后缓存里的 Chrome/驱动信息仍然有效，但 scraper 版本与协议必须
// 重新读 —— 否则设置页会显示「已是最新」而实际刚装完。
func (a *App) invalidateHealth() {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	a.healthKey = ""
	a.healthValue = scraper.Health{}
	a.healthAt = time.Time{}
}
