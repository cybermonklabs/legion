import { expect, test } from "bun:test";
import { resolve } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { build } from "vite";

const sandbox = temporaryDirectories("activity-browser-surfaces", { root: bunModuleRoot() });

/** Builds the actual registration module over the test's surfaces and imports it. */
async function builtRoutes(historyBuild: boolean) {
  const root = await sandbox();
  const entry = resolve(root, "routes.tsx");
  await Bun.write(entry, Bun.file(resolve(import.meta.dir, "routes.tsx")));
  await Bun.write(resolve(root, "surface.ts"), Bun.file(resolve(import.meta.dir, "surface.ts")));
  await Bun.write(
    resolve(root, "surfaces/timeline/index.tsx"),
    `export default { path: "/timeline", label: "Timeline", order: 1, Component: () => null };`
  );
  await Bun.write(
    resolve(root, "surfaces/new-view/index.tsx"),
    `export default { path: "/new-view", label: "New view", order: 2, Component: () => null };`
  );
  await Bun.write(
    resolve(root, "surfaces/history/index.tsx"),
    `export default { path: "/history", label: "History", order: 0, historyServer: true, Component: () => null };`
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
    define: {
      "import.meta.env.VITE_ACTIVITY_HISTORY": historyBuild ? JSON.stringify("1") : "undefined",
    },
    build: {
      outDir,
      minify: false,
      lib: { entry, formats: ["es"], fileName: () => "routes.mjs" },
    },
  });
  // Import the actual built registration module, not a Bun substitute for Vite's glob.
  return import(resolve(outDir, "routes.mjs"));
}

test("the browser build discovers another surface without a list edit", async () => {
  const { resolveSurface, surfaces } = await builtRoutes(false);
  expect(surfaces.map((surface: { path: string }) => surface.path)).toEqual([
    "/timeline",
    "/new-view",
  ]);
  expect(resolveSurface("/")?.path).toBe("/timeline");
  expect(resolveSurface("/new-view")?.label).toBe("New view");
  expect(resolveSurface("/nested")).toBeUndefined();
  expect(resolveSurface("/history")).toBeUndefined();
});

test("the history build shows only the history server's surface, also at /", async () => {
  const { resolveSurface, surfaces } = await builtRoutes(true);
  expect(surfaces.map((surface: { path: string }) => surface.path)).toEqual(["/history"]);
  expect(resolveSurface("/")?.path).toBe("/history");
  expect(resolveSurface("/timeline")).toBeUndefined();
});
