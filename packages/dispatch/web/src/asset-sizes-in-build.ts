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
import { existsSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";

/**
 * The largest file the server keeps of a dashboard build: `routes.MaxRetainedAssetSize` in
 * `packages/envoy/internal/dispatch/routes/assets.go`.
 */
export const MAX_ASSET_BYTES = 8 * 1024 * 1024;

/** The directories of a build, below its dist directory, whose files the server keeps. */
const KEPT_DIRS = ["assets", "source-maps"] as const;

const DIST_DIR = join(import.meta.dir, "..", "dist");

export interface OversizedAsset {
  /** The file's path below the directory read, slash-separated. */
  path: string;
  bytes: number;
}

/** Every file below `dir`, at any depth, larger than `limit` bytes, in path order. */
export function oversizedAssets(dir: string, limit = MAX_ASSET_BYTES): OversizedAsset[] {
  const oversized: OversizedAsset[] = [];
  for (const name of readdirSync(dir, { recursive: true, encoding: "utf8" })) {
    const stat = statSync(join(dir, name));
    if (stat.isFile() && stat.size > limit) {
      oversized.push({ path: name.replaceAll("\\", "/"), bytes: stat.size });
    }
  }
  return oversized.sort((a, b) => a.path.localeCompare(b.path));
}

/** Every `.map` file below `dir`, at any depth, as a slash-separated path, in path order. */
export function sourceMapAssets(dir: string): string[] {
  const maps: string[] = [];
  for (const name of readdirSync(dir, { recursive: true, encoding: "utf8" })) {
    if (!name.endsWith(".map")) continue;
    const stat = statSync(join(dir, name));
    if (stat.isFile()) {
      maps.push(name.replaceAll("\\", "/"));
    }
  }
  return maps.sort((a, b) => a.localeCompare(b));
}

/**
 * Every file of the build in `distDir` that the server keeps, `assets/` then `source-maps/`, larger
 * than `limit` bytes, by its path below `distDir`. It throws where either directory is missing.
 */
export function oversizedBuildFiles(distDir: string, limit = MAX_ASSET_BYTES): OversizedAsset[] {
  return KEPT_DIRS.flatMap((name) => {
    const dir = join(distDir, name);
    if (!existsSync(dir)) {
      throw new Error(
        `No built files found at ${dir}. Run "bun run build:web" before "bun run check:asset-sizes".`
      );
    }
    return oversizedAssets(dir, limit).map((file) => ({ ...file, path: `${name}/${file.path}` }));
  });
}

/**
 * Every refusal line for the build in `distDir`: oversized files in `assets/` and `source-maps/`,
 * then any `.map` file left in `assets/`. It throws where either directory is missing.
 */
export function buildRefusals(distDir: string, limit = MAX_ASSET_BYTES): string[] {
  const refusals = oversizedBuildFiles(distDir, limit).map(
    (file) =>
      `web/dist/${file.path} is ${file.bytes} bytes, over the ${limit}-byte limit: the server refuses to boot on this build.`
  );
  for (const map of sourceMapAssets(join(distDir, "assets"))) {
    refusals.push(
      `web/dist/assets/${map} is a source map; the server publishes every file of dist/assets and serves it publicly, so maps must be in web/dist/source-maps.`
    );
  }
  return refusals;
}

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
