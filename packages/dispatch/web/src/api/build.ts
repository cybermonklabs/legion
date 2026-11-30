// The build this page runs, as the page names it to Dispatch on every request
// (`DISPATCH_WEB_BUILD_HEADER`) and on its live socket (`LIVE_SOCKET_WEB_BUILD_PARAM`), and as the
// deployment check compares it with the builds Dispatch serves (`DeploymentResilience`).

/** The path of a build's entry chunk, the one script a built page's `index.html` loads under
 *  `/assets/index-*`: the value Dispatch's build registry and `GET /api/v1/dashboard/builds` name
 *  a build by. */
export const ENTRY_CHUNK_PATH = /^\/assets\/index-[^/]+\.js$/;

declare const __DISPATCH_BUILD__: string;

/**
 * The page's build: the entry chunk its `index.html` loaded, else the build ID Vite defines, which
 * a page served by Vite's dev server (it loads `/src/main.tsx`) names instead, else nothing where
 * neither is defined (bun's test runner defines no build ID). Read anew on each call, since it is
 * a short walk of the page's scripts.
 */
export function runningBuild(): string {
  for (const script of document.querySelectorAll<HTMLScriptElement>("script[src]")) {
    const source = script.src;
    const path = source.startsWith("/") ? source.split(/[?#]/, 1)[0] : new URL(source).pathname;
    if (path !== undefined && ENTRY_CHUNK_PATH.test(path)) return path;
  }
  // The build ID keeps Vite's entry chunk distinct for every deployment, including a rebuild with
  // no source change: vite.config.ts defines it, and this reference writes it into the entry chunk,
  // so it stays. `typeof` reads an undefined global as no build rather than throwing.
  return typeof __DISPATCH_BUILD__ === "string" ? __DISPATCH_BUILD__ : "";
}
