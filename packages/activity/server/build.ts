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
        const routes = entries.map((entry, index) => ({ entry, alias: `surface${index}` }));
        const imports = routes.map(
          ({ entry, alias }) => `import * as ${alias} from ${JSON.stringify(entry)};`
        );
        return {
          contents: `${imports.join("\n")}\nexport async function loadSurfaceModules() { return [${routes.map(({ alias }) => alias).join(", ")}]; }`,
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
