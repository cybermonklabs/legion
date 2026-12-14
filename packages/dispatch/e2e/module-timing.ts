/** Config-body fallback only. Entry commands preload the observer before Playwright binds loaders.
 * An inline command without that preload records its earlier config/call-count gap as unknown.
 * A config imported by an unrelated Node/Bun process never starts an invocation. */
import { createRequire } from "node:module";
import { listsRows } from "./playwright-argv";

if (process.env.GITHUB_ACTIONS === "true" || process.env.DISPATCH_E2E_MODULE_TIMING === "1") {
  const observer = createRequire(import.meta.url)("./tools/module-timing-preload.cjs") as {
    activateLate(listing: boolean): void;
  };
  observer.activateLate(listsRows(process.argv));
}
