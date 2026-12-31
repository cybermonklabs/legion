import { resolve } from "node:path";
import type { BunPlugin } from "bun";
import { surfaceDirectory, surfacePaths } from "./surface-paths";

export function surfaceIndexPlugin(directory = surfaceDirectory): BunPlugin {
  const entries = surfacePaths(directory);
  return {
    name: "activity-surface-index",
    setup(builder) {
      builder.onLoad({ filter: /(?:^|\/)surface-modules\.ts$/ }, ({ path }) => {
        if (path !== resolve(import.meta.dir, "surface-modules.ts")) return undefined;
        const imports = entries.map((entry) => `import(${JSON.stringify(entry)})`);
        return {
          contents: `export function loadSurfaceModules() { return Promise.all([${imports.join(", ")}]); }`,
          loader: "ts",
        };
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
