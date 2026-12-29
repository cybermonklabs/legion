import { expect, test } from "bun:test";
import { resolve } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { build } from "vite";

const sandbox = temporaryDirectories("activity-browser-surfaces", { root: bunModuleRoot() });

test("the browser build discovers another surface without a list edit", async () => {
  const root = await sandbox();
  const entry = resolve(root, "routes.tsx");
  await Bun.write(entry, Bun.file(resolve(import.meta.dir, "routes.tsx")));
  await Bun.write(
    resolve(root, "surfaces/timeline/index.tsx"),
    `export default { path: "/timeline", label: "Timeline", order: 1, Component: () => null };`
  );
  await Bun.write(
    resolve(root, "surfaces/new-view/index.tsx"),
    `export default { path: "/new-view", label: "New view", order: 2, Component: () => null };`
  );
  await Bun.write(
    resolve(root, "surfaces/timeline/nested/index.tsx"),
    `throw new Error("A nested directory is not a browser surface.");`
  );
  const outDir = resolve(root, "dist");
  await build({
    root,
    configFile: false,
    logLevel: "error",
    build: {
      outDir,
      minify: false,
      lib: { entry, formats: ["es"], fileName: () => "routes.mjs" },
    },
  });
  // Import the actual built registration module, not a Bun substitute for Vite's glob.
  const { browserSurfaceRegistry } = await import(resolve(outDir, "routes.mjs"));
  const { resolveSurface, surfaces } = browserSurfaceRegistry();
  expect(surfaces.map((surface: { path: string }) => surface.path)).toEqual([
    "/timeline",
    "/new-view",
  ]);
  expect(resolveSurface("/")?.path).toBe("/timeline");
  expect(resolveSurface("/new-view")?.label).toBe("New view");
  expect(resolveSurface("/nested")).toBeUndefined();
});
