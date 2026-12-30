import { afterEach, expect, test } from "bun:test";
import {
  chmodSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { bundledDependencyRoots } from "./bundled-dependencies";
import { thirdPartyNotices } from "./third-party-notices";

const scratch: string[] = [];
afterEach(() => {
  for (const directory of scratch.splice(0)) rmSync(directory, { recursive: true, force: true });
});

function root(): string {
  const directory = realpathSync(mkdtempSync(join(tmpdir(), "bundled-dependencies-")));
  scratch.push(directory);
  return directory;
}

function writePackage(directory: string, manifest: object): void {
  mkdirSync(directory, { recursive: true });
  writeFileSync(join(directory, "package.json"), JSON.stringify(manifest));
}

test("a package that bundles nothing ships no dependency", () => {
  const plugin = join(root(), "plugin");
  writePackage(plugin, { name: "plugin", version: "1.0.0" });
  expect(bundledDependencyRoots(plugin)).toEqual([]);
});

test("each bundled package and every package it depends on, in a flat install", () => {
  const plugin = join(root(), "plugin");
  writePackage(plugin, { name: "plugin", version: "1.0.0", bundledDependencies: ["a"] });
  writePackage(join(plugin, "node_modules", "a"), {
    name: "a",
    version: "1.0.0",
    dependencies: { b: "^1" },
  });
  writePackage(join(plugin, "node_modules", "b"), {
    name: "b",
    version: "1.0.0",
    dependencies: { c: "^1" },
  });
  writePackage(join(plugin, "node_modules", "c"), { name: "c", version: "1.0.0" });
  writePackage(join(plugin, "node_modules", "unbundled"), { name: "unbundled", version: "1.0.0" });
  expect(bundledDependencyRoots(plugin)).toEqual(
    ["a", "b", "c"].map((name) => join(plugin, "node_modules", name))
  );
});

test("an isolated install's links are followed to each package's own directory", async () => {
  const base = root();
  const store = join(base, "node_modules", ".bun");
  const plugin = join(base, "packages", "plugin");
  const manifest = { name: "plugin", version: "1.0.0", bundledDependencies: ["a"] };
  writePackage(plugin, manifest);
  writePackage(join(store, "a@1", "node_modules", "a"), {
    name: "a",
    version: "1",
    dependencies: { b: "1" },
  });
  writePackage(join(store, "b@1", "node_modules", "b"), {
    name: "b",
    version: "1",
    license: "MIT",
  });
  symlinkSync(join(store, "b@1", "node_modules", "b"), join(store, "a@1", "node_modules", "b"));
  mkdirSync(join(plugin, "node_modules"));
  symlinkSync(join(store, "a@1", "node_modules", "a"), join(plugin, "node_modules", "a"));
  const original = [
    join(store, "a@1", "node_modules", "a"),
    join(store, "b@1", "node_modules", "b"),
  ] as const;
  expect(bundledDependencyRoots(plugin)).toEqual(original);

  const staged = join(base, "stage");
  writePackage(staged, manifest);
  const sourceManifest = join(original[1], "package.json");
  chmodSync(sourceManifest, 0o664);
  const before = statSync(sourceManifest);
  const stage = Bun.spawnSync([
    process.execPath,
    join(import.meta.dir, "bundled-dependencies.ts"),
    "--stage",
    plugin,
    staged,
  ]);
  expect(stage.exitCode, stage.stderr.toString()).toBe(0);
  const stagedRoots = bundledDependencyRoots(staged);
  expect(stagedRoots).toHaveLength(original.length);
  expect(stagedRoots.every((directory) => directory.startsWith(`${staged}/`))).toBe(true);
  const stagedB = stagedRoots[1];
  if (stagedB === undefined) throw new Error("the transitive package was not staged");
  const stagedManifest = join(stagedB, "package.json");
  expect(readFileSync(stagedManifest)).toEqual(readFileSync(sourceManifest));
  expect(await thirdPartyNotices([stagedManifest], staged)).toContain("b@1");
  chmodSync(stagedManifest, 0o644);
  const after = statSync(sourceManifest);
  expect({ mode: after.mode, ino: after.ino, ctimeMs: after.ctimeMs }).toEqual({
    mode: before.mode,
    ino: before.ino,
    ctimeMs: before.ctimeMs,
  });
});

test("a bundled package that is not installed is refused, naming it", () => {
  const plugin = join(root(), "plugin");
  writePackage(plugin, { name: "plugin", version: "1.0.0", bundledDependencies: ["missing"] });
  expect(() => bundledDependencyRoots(plugin)).toThrow("no package missing is installed above");
});
