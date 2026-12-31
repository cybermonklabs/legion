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

/**
 * Builds the server into `destination` and returns the paths of its files in the order a compiled
 * executable takes them (`build-preview.sh`): the service, then the script of its surface
 * launcher's worker thread, which `surface-child.ts` finds beside the service's own file.
 * `service` replaces the service's entry, for a test.
 */
export async function buildServer(
  destination: string,
  service = resolve(import.meta.dir, "index.ts")
): Promise<string[]> {
  const files: string[] = [];
  for (const [entry, file] of [
    [service, "activity-server.js"],
    [resolve(import.meta.dir, "surface-launcher.ts"), "surface-launcher.js"],
  ] as const) {
    const result = await Bun.build({
      entrypoints: [entry],
      outdir: resolve(destination),
      target: "bun",
      naming: file,
      plugins: [surfaceIndexPlugin()],
    });
    if (!result.success) throw new AggregateError(result.logs, "The Activity server build failed.");
    files.push(resolve(destination, file));
  }
  return files;
}

if (import.meta.main) {
  const destination = process.argv[2];
  if (!destination) throw new Error("Supply an output directory for the Activity server.");
  for (const file of await buildServer(destination)) console.log(file);
}
