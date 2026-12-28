import { resolve } from "node:path";
import type { BunPlugin } from "bun";
import { surfaceDirectory, surfacePaths, webSurfaceDirectory } from "./surface-paths";

/**
 * The source of a module whose `loader` returns `entries` in order, imported at build time: each
 * entry's whole module, or its export named `binding`.
 */
function staticIndex(loader: string, entries: readonly string[], binding?: string) {
  const imports = entries.map(
    (entry, index) =>
      `import ${binding ? `{ ${binding} as entry${index} }` : `* as entry${index}`} from ${JSON.stringify(entry)};`
  );
  const names = entries.map((_, index) => `entry${index}`);
  return `${imports.join("\n")}\nexport async function ${loader}() { return [${names.join(", ")}]; }`;
}

/**
 * Replaces the modules that discover entries on disk with static imports of the same entries:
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
      staticIndex("loadFirstReads", surfacePaths(pages, "first-read.ts"), "firstRead"),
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
