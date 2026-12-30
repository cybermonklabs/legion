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
