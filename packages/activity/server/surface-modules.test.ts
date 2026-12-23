import { expect, test } from "bun:test";
import { resolve } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { surfaceIndexPlugin } from "./build";
import { loadSurfaceModules } from "./surface-modules";

const directory = temporaryDirectories("activity-surfaces", { root: bunModuleRoot() });

test("a conventional surface appears in the built app without editing a list", async () => {
  const root = await directory();
  const entries = resolve(root, "surfaces");
  await Bun.write(
    resolve(root, "app.ts"),
    `import { loadSurfaceModules } from ${JSON.stringify(resolve(import.meta.dir, "surface-modules.ts"))}; export const surfaces = await loadSurfaceModules();`
  );
  await Bun.write(resolve(entries, "ignored.ts"), 'throw Error("Not a surface");');
  await Bun.write(
    resolve(entries, "probe/index.ts"),
    'export const routes = function probeRoutes() { return ["/api/probe"]; };'
  );
  await Bun.write(
    resolve(entries, "probe/nested/index.ts"),
    'throw Error("Not a direct surface");'
  );
  expect((await loadSurfaceModules(entries)).map((module) => module.routes.name)).toEqual([
    "probeRoutes",
  ]);
  const built = await Bun.build({
    entrypoints: [resolve(root, "app.ts")],
    target: "bun",
    plugins: [surfaceIndexPlugin(entries)],
  });
  expect(built.success).toBe(true);
  const output = built.outputs[0];
  if (!output) throw new Error("No built test app");
  const bundled = resolve(root, "bundle.js");
  await Bun.write(bundled, output);
  const { surfaces } = await import(bundled);
  expect(surfaces.map((module: { routes: () => string[] }) => module.routes())).toEqual([
    ["/api/probe"],
  ]);
});
