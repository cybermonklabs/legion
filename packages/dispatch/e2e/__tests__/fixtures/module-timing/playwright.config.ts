/** Job: the Playwright project the module-timing tests run under
 *  `e2e/tools/module-timing-preload.cjs`, with no browser and no stack: one worker, the planted
 *  specs its environment selects, the global hooks and reporter of MODULE_TIMING_LIFECYCLE, a
 *  load hook that witnesses the heavy source's transform, and the observer faults of
 *  `observer-fault.ts`. */
import "../../../module-timing";
import "./config-dependency";
import { registerHooks } from "node:module";
import { fileURLToPath } from "node:url";
import { defineConfig } from "@playwright/test";
import { faultObserver } from "./observer-fault";
import { event, heavySourceURL } from "./witness";

faultObserver();
const heavyURL = heavySourceURL();
registerHooks({
  load(url, context, next) {
    if (url !== heavyURL) return next(url, context);
    const entryNs = process.hrtime.bigint().toString();
    const result = next(url, context);
    event("transform-load", entryNs, {
      typesStripped: !String(result.source).includes(": { value: number }"),
      sourceLength: String(result.source).length,
    });
    return result;
  },
});

export default defineConfig({
  testDir: fileURLToPath(new URL(".", import.meta.url)),
  testMatch:
    process.env.MODULE_TIMING_KILL === "1"
      ? /killed\.fixture\.ts$/
      : process.env.MODULE_TIMING_BROKEN === "1"
        ? /broken\.fixture\.ts$/
        : /(?:first|second)\.fixture\.ts$/,
  outputDir: process.env.MODULE_TIMING_OUTPUT,
  workers: 1,
  fullyParallel: process.env.MODULE_TIMING_GROUPS === "1",
  globalSetup:
    process.env.MODULE_TIMING_SETUP_THROW === "1"
      ? "./throwing-setup.ts"
      : process.env.MODULE_TIMING_LIFECYCLE === "1" || process.env.MODULE_TIMING_AMBIGUOUS === "1"
        ? "./global-setup.ts"
        : undefined,
  globalTeardown:
    process.env.MODULE_TIMING_AMBIGUOUS === "1"
      ? "./global-setup.ts"
      : process.env.MODULE_TIMING_LIFECYCLE === "1"
        ? "./global-teardown.ts"
        : undefined,
  retries: 0,
  // A fixture run given `--reporter=json` reads its report from stdout. Under GitHub Actions
  // the git-commit-info plugin writes a line to stdout when a `git` call passes its 3-second
  // limit, and fetches the pull request's base into the checkout, so a fixture run captures no
  // git information.
  captureGitInfo: { commit: false, diff: false },
  reporter: [
    ["list"],
    ["json", { outputFile: process.env.MODULE_TIMING_REPORT }],
    ...(process.env.MODULE_TIMING_LIFECYCLE === "1" ? [["./reporter.ts"] as [string]] : []),
  ],
});
