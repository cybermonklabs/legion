/**
 * Checks the web build in `web/dist` (`bun run check:asset-sizes`, the last check of
 * //packages/dispatch:build, scripts/build-checks.sh):
 *
 * 1. Every file the server keeps (`web/dist/assets` and `web/dist/source-maps`) is at most
 *    `MAX_ASSET_BYTES`. Every server process publishes its build's assets and source maps to
 *    Dispatch's database at boot, so another build's tab can load them from it, and refuses to
 *    boot on a larger file (`dispatch: publish dashboard assets`), which stalls a rolling update.
 * 2. `web/dist/assets` holds no `.map` file at any depth. The web build moves every source map to
 *    `web/dist/source-maps` (`hiddenSourceMaps` in `web/vite.config.ts`), and the server publishes
 *    every file of `dist/assets` and serves it publicly, so a map left there would be public.
 */
import { join } from "node:path";
import { buildRefusals, KEPT_DIRS, MAX_ASSET_BYTES } from "./asset-sizes";

const DIST_DIR = join(import.meta.dir, "..", "dist");

function main(): void {
  const refusals = buildRefusals(DIST_DIR);
  for (const line of refusals) {
    console.error(line);
  }
  if (refusals.length > 0) {
    process.exit(1);
  }
  const kept = KEPT_DIRS.map((name) => `web/dist/${name}`).join(" and ");
  console.log(
    `Every file of ${kept} is at most ${MAX_ASSET_BYTES} bytes, and web/dist/assets holds no .map file.`
  );
}

if (import.meta.main) {
  main();
}
