// Compatibility bridge for the shared update-center.js UI. The shared file is
// pinned by hash across the four desktop projects and still calls the Wails v2
// globals; this project keeps the file untouched and maps those calls onto the
// generated v3 bindings and runtime. The old v2 builds keep their own bundled
// copy, so upgrading from v2 to v3 continues to work.
import { Browser, Window } from "@wailsio/runtime";
import { Service as UpdateService } from "../wailsjs/videolib/internal/updatecore/index.js";

type LegacyRuntime = {
  BrowserOpenURL?: (url: string) => void;
  WindowShow?: () => void;
};

declare global {
  interface Window {
    go?: { updatecore?: { Service?: typeof UpdateService } };
    runtime?: LegacyRuntime;
  }
}

const service = UpdateService;
window.go = {
  ...(window.go ?? {}),
  updatecore: { ...(window.go?.updatecore ?? {}), Service: service },
};
window.runtime = {
  ...(window.runtime ?? {}),
  BrowserOpenURL: (url: string) => {
    void Browser.OpenURL(url).catch((err) => {
      console.warn("打开外部链接失败：", err);
    });
  },
  WindowShow: () => {
    void Window.Show().catch((err) => {
      console.warn("显示窗口失败：", err);
    });
  },
};
