import { expect, test } from "bun:test";
import { mkdirSync, readdirSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";
import { loadConfigFromFile } from "vite";

// Vite 5 loads a config by bundling it into a file and importing that file. The root package.json
// patches Vite 5.4.21 (patches/vite@5.4.21.patch) to write that file in a directory of its own under
// the system's temporary directory and remove the directory once the config is loaded. Upstream
// writes it beside the config, an untracked file of the checkout while it exists, which a Go build
// in the checkout then stamps as a modified tree (scripts/e2e/lib/built-from.sh refuses that
// binary). Under the nearest node_modules it would be an entry the Bun install check refuses
// (bazel/tools/bun-checkout.sh). This file's TMPDIR is its own, so every vite-config-* directory
// in it is a load of this file's, and the rows run one at a time.

const packageDir = resolve(import.meta.dir, "../..");
const fileTmpdir = temporaryTmpdir("config-load-tmpdir");
const trees = temporaryDirectories("config-load-tree");

/** The vite-config-* directories in this file's TMPDIR. */
function bundleDirectories(): string[] {
  return readdirSync(tmpdir())
    .filter((name) => name.startsWith("vite-config-"))
    .sort();
}

// Read by the probe config as it is evaluated, while its bundle exists: what sits beside it, in the
// node_modules above it, and in each vite-config-* directory of TMPDIR, with the bundle's time and
// random suffix taken out.
const PROBE = `import { readdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
const web = import.meta.dirname;
export default {
  define: {
    __probe: JSON.stringify({
      beside: readdirSync(web).filter((name) => name !== "probe.config.mts"),
      nodeModules: readdirSync(join(web, "..", "node_modules")),
      bundleDirectories: readdirSync(tmpdir())
        .filter((name) => name.startsWith("vite-config-"))
        .map((name) =>
          readdirSync(join(tmpdir(), name)).map((file) => file.replace(/\\.timestamp-\\d+-[0-9a-f]+\\.mjs$/, ".timestamp.mjs"))
        ),
    }),
  },
};
`;

test("a config is bundled in a directory of its own outside its tree, which is gone once it is loaded", async () => {
  expect(tmpdir()).toBe(fileTmpdir);
  const tree = trees();
  mkdirSync(join(tree, "node_modules"));
  mkdirSync(join(tree, "web"));
  writeFileSync(join(tree, "web", "probe.config.mts"), PROBE);
  const loaded = await loadConfigFromFile(
    { command: "build", mode: "production" },
    join(tree, "web", "probe.config.mts")
  );
  expect(JSON.parse(String(loaded?.config.define?.__probe))).toEqual({
    beside: [],
    nodeModules: [],
    bundleDirectories: [["probe.config.mts.timestamp.mjs"]],
  });
  expect({
    bundleDirectories: bundleDirectories(),
    web: readdirSync(join(tree, "web")),
    nodeModules: readdirSync(join(tree, "node_modules")),
  }).toEqual({ bundleDirectories: [], web: ["probe.config.mts"], nodeModules: [] });
});

test("the dashboard's config loads with its plugins and leaves nothing beside it or in node_modules", async () => {
  const web = join(packageDir, "web");
  const before = {
    bundleDirectories: bundleDirectories(),
    web: readdirSync(web).sort(),
    nodeModules: readdirSync(join(packageDir, "node_modules")).sort(),
  };
  const loaded = await loadConfigFromFile(
    { command: "build", mode: "production" },
    join(web, "vite.config.ts")
  );
  expect(loaded?.path).toBe(join(web, "vite.config.ts"));
  expect((loaded?.config.plugins ?? []).flat().length).toBeGreaterThan(0);
  expect({
    bundleDirectories: bundleDirectories(),
    web: readdirSync(web).sort(),
    nodeModules: readdirSync(join(packageDir, "node_modules")).sort(),
  }).toEqual({ ...before, bundleDirectories: [] });
});
