import "../../../tools/module-timing";
import { channel } from "node:diagnostics_channel";
import { registerHooks } from "node:module";
import { fileURLToPath, pathToFileURL } from "node:url";
import { defineConfig } from "@playwright/test";
import { event } from "./witness";

const heavyFile =
  process.env.TEST_WORKER_INDEX === undefined
    ? process.env.MODULE_TIMING_HEAVY
    : process.env.MODULE_TIMING_WORKER_HEAVY;
if (!heavyFile) throw new Error("Module timing heavy source path is required");
const heavyURL = pathToFileURL(heavyFile).href;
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
    process.env.MODULE_TIMING_BROKEN === "1"
      ? /broken\.fixture\.ts$/
      : /(?:first|second)\.fixture\.ts$/,
  outputDir: process.env.MODULE_TIMING_OUTPUT,
  workers: 1,
  retries: 0,
  reporter: [["list"], ["json", { outputFile: process.env.MODULE_TIMING_REPORT }]],
});
