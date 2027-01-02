import { expect, test } from "bun:test";
import { build, type ModulePreloadOptions, type PluginOption } from "vite";

import { preloadWhatIsMissing } from "../web/scripts/preload-lists";

const MODULES: Readonly<Record<string, string>> = {
  main: `import { underShared } from "shared";
    export const held = underShared;
    export const late = () => import("late");
    export const view = () => import("view");`,
  shared: `import { deepest } from "under-shared"; export const underShared = [deepest];`,
  "under-shared": `export const deepest = { at: "under-shared" };`,
  late: `export const late = { at: "late" };`,
  view: `import { deepest } from "under-shared";
    import { underShared } from "shared";
    import { late } from "late";
    import { own } from "view-only";
    export const shown = [deepest, underShared, late, own];
    export const leaf = () => import("leaf");`,
  "view-only": `export const own = { at: "view-only" };`,
  leaf: `import { underShared } from "shared";
    import { own } from "view-only";
    import { last } from "leaf-only";
    export const leaves = [underShared, own, last];`,
  "leaf-only": `export const last = { at: "leaf-only" };`,
};

async function preloadLists(
  plugins: readonly PluginOption[],
  modulePreload?: ModulePreloadOptions
): Promise<Readonly<Record<string, readonly string[]>>> {
  const built = await build({
    configFile: false,
    logLevel: "silent",
    plugins: [
      {
        name: "modules-in-memory",
        resolveId: (id) => (Object.hasOwn(MODULES, id) ? id : undefined),
        load: (id) => MODULES[id],
      },
      ...plugins,
    ],
    build: {
      minify: false,
      modulePreload,
      rollupOptions: {
        input: "main",
        preserveEntrySignatures: "strict",
        output: {
          chunkFileNames: "[name].js",
          entryFileNames: "[name].js",
          manualChunks: (id) => (Object.hasOwn(MODULES, id) ? id : undefined),
        },
      },
      target: "esnext",
      write: false,
    },
  });
  if (!("output" in built)) throw new Error("one build, one output");
  const lists: Record<string, readonly string[]> = {};
  for (const chunk of built.output) {
    if (chunk.type !== "chunk") continue;
    const named = chunk.code.match(/m\.f=(\[[^\]]*\])/)?.[1];
    const names: readonly string[] = named === undefined ? [] : JSON.parse(named);
    for (const [, target, places] of chunk.code.matchAll(
      /import\('\.\/([\w-]+)\.js'\),\s*true\s*\?\s*(?:__vite__mapDeps\(\[([\d,]*)\]\)|\[\])/g
    )) {
      const list = places ? places.split(",").map((place) => names[Number(place)] ?? "") : [];
      lists[`${chunk.name} opens ${target}`] = list.toSorted();
    }
  }
  return lists;
}

test("a script that opens another one preloads what it does not hold already", async () => {
  expect(await preloadLists([])).toEqual({
    "main opens late": [],
    "main opens view": ["late.js", "shared.js", "under-shared.js", "view-only.js", "view.js"],
    "view opens leaf": ["leaf-only.js", "leaf.js", "shared.js", "under-shared.js", "view-only.js"],
  });

  const { modulePreload, plugin } = preloadWhatIsMissing();
  expect(await preloadLists([plugin], modulePreload)).toEqual({
    "main opens late": [],
    "main opens view": ["late.js", "view-only.js", "view.js"],
    "view opens leaf": ["leaf-only.js", "leaf.js"],
  });
});
