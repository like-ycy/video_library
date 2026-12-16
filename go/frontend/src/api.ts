import { Events } from "@wailsio/runtime";
import { App as AppBindings } from "../wailsjs/videolib/index.js";
import type { Backend, Events as AppEvents } from "./types";

// 后端方法经 Wails v3 生成的 TypeScript bindings 调用（不依赖 window.go 全局）。
export function call<K extends keyof Backend>(
  method: K,
  ...args: Parameters<Backend[K]>
): ReturnType<Backend[K]> {
  const fn = (AppBindings as unknown as Record<string, unknown>)[method];
  if (typeof fn !== "function")
    return Promise.reject(new Error(`后端没有方法 ${String(method)}`)) as ReturnType<
      Backend[K]
    >;
  return (
    fn as (...values: Parameters<Backend[K]>) => ReturnType<Backend[K]>
  )(...args);
}

export function on<K extends keyof AppEvents>(
  event: K,
  handler: (payload: AppEvents[K]) => void,
) {
  // v3 的事件回调参数是 { name, data, sender }，业务只关心 data。
  return Events.On(event, (ev) => handler(ev.data as AppEvents[K]));
}
