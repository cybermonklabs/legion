import { readFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { build, type Plugin } from "vite";
import config from "../web/vite.config";

const [replacement, outDir] = process.argv.slice(2);
if (!replacement || !outDir || process.argv.length !== 4) {
  throw new Error("usage: bun composed-work-views-build.ts PATCHED_STEPS_TAB OUTPUT_DIRECTORY");
}
const original = fileURLToPath(new URL("../web/src/features/steps/StepsTab.tsx", import.meta.url));
const legacySteps: Plugin = {
  name: "composed-work-views-legacy-steps",
  enforce: "pre",
  load(id) {
    if (id !== original) return;
    return readFile(replacement, "utf8");
  },
};
await build({
  ...config,
  configFile: false,
  plugins: [legacySteps, ...(config.plugins ?? [])],
  build: { ...config.build, outDir },
});
