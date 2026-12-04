import { existsSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";

/**
 * The largest file the server keeps of a dashboard build: `routes.MaxRetainedAssetSize` in
 * `packages/envoy/internal/dispatch/routes/assets.go`. Every server process publishes its build's
 * assets to Dispatch's database at boot, so another build's tab can load them from it, and refuses
 * to boot on a build holding a larger file (`dispatch: publish dashboard assets`), which stalls a
 * rolling update. It stores the build's source maps (`dist/source-maps`) with its assets, so a map
 * larger than this stops the boot's publish too. This check refuses such a build in CI instead.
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

function main(): void {
  const oversized = oversizedBuildFiles(DIST_DIR);
  for (const file of oversized) {
    console.error(
      `web/dist/${file.path} is ${file.bytes} bytes, over the ${MAX_ASSET_BYTES}-byte limit: the server refuses to boot on this build.`
    );
  }
  if (oversized.length > 0) {
    process.exit(1);
  }
  const kept = KEPT_DIRS.map((name) => `web/dist/${name}`).join(" and ");
  console.log(`Every file of ${kept} is at most ${MAX_ASSET_BYTES} bytes.`);
}

if (import.meta.main) {
  main();
}
