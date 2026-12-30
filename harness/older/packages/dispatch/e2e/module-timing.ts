import { createRequire } from "node:module";
import { listsRows } from "./playwright-argv";

if (process.env.GITHUB_ACTIONS === "true" || process.env.DISPATCH_E2E_MODULE_TIMING === "1") {
  const observer = createRequire(import.meta.url)("./tools/module-timing-preload.cjs") as {
    activateLate(listing: boolean): void;
  };
  observer.activateLate(listsRows(process.argv));
}
