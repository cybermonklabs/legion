import { DASHBOARD_ENTRY_CHUNK_PATTERN } from "@legion/contracts/dispatch-api-limits";

declare const __DISPATCH_BUILD__: string;

export function runningEntry(): string {
  for (const script of document.head.querySelectorAll<HTMLScriptElement>("script[src]")) {
    const source = script.src;
    const path = source.startsWith("/") ? source.split(/[?#]/, 1)[0] : new URL(source).pathname;
    if (path !== undefined && DASHBOARD_ENTRY_CHUNK_PATTERN.test(path)) return path;
  }
  return "";
}

export function runningBuild(): string {
  return runningEntry() || (typeof __DISPATCH_BUILD__ === "string" ? __DISPATCH_BUILD__ : "");
}
