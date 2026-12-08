import "../../../tools/module-timing";
import "./config-dependency";
import { channel } from "node:diagnostics_channel";
import { registerHooks } from "node:module";
import { fileURLToPath } from "node:url";
import { defineConfig } from "@playwright/test";
import { event, heavySourceURL } from "./witness";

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
event("subscriptions", process.hrtime.bigint().toString(), {
  subscribed: channel("tracing:module.import:start").hasSubscribers,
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
  globalSetup: process.env.MODULE_TIMING_LIFECYCLE === "1" ? "./global-setup.ts" : undefined,
  globalTeardown: process.env.MODULE_TIMING_LIFECYCLE === "1" ? "./global-teardown.ts" : undefined,
  retries: 0,
  reporter: [
    ["list"],
    ["json", { outputFile: process.env.MODULE_TIMING_REPORT }],
    ...(process.env.MODULE_TIMING_LIFECYCLE === "1" ? [["./reporter.ts"] as [string]] : []),
  ],
});
