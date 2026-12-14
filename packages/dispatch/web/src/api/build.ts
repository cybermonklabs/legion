// The build this page runs, as the page names it to Dispatch on every request
// (`DISPATCH_WEB_BUILD_HEADER`) and on its two sockets, `/ws/live` and `/ws/doc`
// (`LIVE_SOCKET_WEB_BUILD_PARAM`), both through `request-context.ts`, and as the deployment check
// compares it with the builds Dispatch serves (`DeploymentResilience`).
import { DASHBOARD_ENTRY_CHUNK_PATTERN } from "@legion/contracts/dispatch-api-limits";

declare const __DISPATCH_BUILD__: string;

/**
 * The page's build: the entry chunk its `index.html` loaded, else the build ID Vite defines, which
 * a page served by Vite's dev server (it loads `/src/main.tsx`) names instead, else nothing where
 * neither is defined (bun's test runner defines no build ID). Read anew on each call, from the
 * scripts of the page's `<head>` alone, where the built page loads its entry chunk: every request
 * calls this, and a walk of the whole document would cost a large Conversation seconds of its
 * draw.
 */
export function runningBuild(): string {
  for (const script of document.head.querySelectorAll<HTMLScriptElement>("script[src]")) {
    const source = script.src;
    const path = source.startsWith("/") ? source.split(/[?#]/, 1)[0] : new URL(source).pathname;
    if (path !== undefined && DASHBOARD_ENTRY_CHUNK_PATTERN.test(path)) return path;
  }
  // The build ID keeps Vite's entry chunk distinct for every deployment, including a rebuild with
  // no source change: vite.config.ts defines it, and this reference writes it into the entry chunk,
  // so it stays. `typeof` reads an undefined global as no build rather than throwing.
  return typeof __DISPATCH_BUILD__ === "string" ? __DISPATCH_BUILD__ : "";
}
