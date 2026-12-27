import { existsSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";

export const MAX_ASSET_BYTES = 8 * 1024 * 1024;

const KEPT_DIRS = ["assets", "source-maps"] as const;

const DIST_DIR = join(import.meta.dir, "..", "dist");

export interface OversizedAsset {
  path: string;
  bytes: number;
}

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

function sourceMapAssets(dir: string): string[] {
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
