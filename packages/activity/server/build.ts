import { resolve } from "node:path";
import type { BunPlugin } from "bun";
import { surfaceDirectory, surfacePaths, webSurfaceDirectory } from "./surface-paths";

/**
 * The source of a loader that imports the entries when it runs and returns them in discovery
 * order. A page's module goes through the validation that the source loader uses.
 */
function staticIndex(loader: string, entries: readonly string[], checkFirstReads = false) {
  const check = `import { checkFirstRead } from ${JSON.stringify(resolve(import.meta.dir, "http.ts"))};\n`;
  const loads = entries.map((entry) => {
    const load = `import(${JSON.stringify(entry)})`;
    return checkFirstReads
      ? `${load}.then((module) => checkFirstRead(module, ${JSON.stringify(entry)}))`
      : load;
  });
  return `${checkFirstReads ? check : ""}export function ${loader}() { return Promise.all([${loads.join(", ")}]); }`;
}

/**
 * Replaces the modules that discover entries on disk with loaders that import the same entries:
 * `surface-modules.ts` (each `surfaces/<name>/index.ts`) and `first-reads.ts` (each page's
 * `first-read.ts` under `pages`).
 */
export function surfaceIndexPlugin({
  surfaces = surfaceDirectory,
  pages = webSurfaceDirectory,
}: {
  surfaces?: string;
  pages?: string;
} = {}): BunPlugin {
  const indexes = new Map([
    [
      resolve(import.meta.dir, "surface-modules.ts"),
      staticIndex("loadSurfaceModules", surfacePaths(surfaces)),
    ],
    [
      resolve(import.meta.dir, "first-reads.ts"),
      staticIndex("loadFirstReads", surfacePaths(pages, "first-read.ts"), true),
    ],
  ]);
  return {
    name: "activity-surface-index",
    setup(builder) {
      builder.onLoad({ filter: /(?:^|\/)(?:surface-modules|first-reads)\.ts$/ }, ({ path }) => {
        const contents = indexes.get(path);
        return contents === undefined ? undefined : { contents, loader: "ts" };
      });
    },
  };
}

if (import.meta.main) {
  const destination = process.argv[2];
  if (!destination) throw new Error("Supply an output directory for the Activity server.");
  const result = await Bun.build({
    entrypoints: [resolve(import.meta.dir, "index.ts")],
    outdir: resolve(destination),
    target: "bun",
    naming: "activity-server.js",
    plugins: [surfaceIndexPlugin()],
  });
  if (!result.success) throw new AggregateError(result.logs, "The Activity server build failed.");
}
