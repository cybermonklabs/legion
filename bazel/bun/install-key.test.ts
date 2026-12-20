import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";

// The rows of //bazel/bun:install_key_test: install-key.ts, run on a workspace this file builds.
// The key stays as it was for a manifest edit the install does not read (a script, a version, a
// note) and changes for each kind of input the install does read; a read of a file the arguments
// do not declare fails.

const script = path.join(import.meta.dir, "install-key.ts");

type Files = Record<string, string>;

const BASE: Files = {
  ".bun-version": "1.4.4\n",
  "bun.lock": '{ "lockfileVersion": 1 }\n',
  "package.json": JSON.stringify({
    name: "root",
    workspaces: ["packages/a", "packages/b"],
    patchedDependencies: { "left-pad@1.3.0": "patches/left-pad@1.3.0.patch" },
    scripts: { test: "bun test" },
  }),
  "packages/a/package.json": JSON.stringify({
    name: "@w/a",
    version: "0.1.0",
    dependencies: { sdk: "file:./sdk.tgz" },
    scripts: { build: "bun build" },
  }),
  "packages/a/sdk.tgz": "tarball bytes",
  "packages/b/package.json": JSON.stringify({
    name: "@w/b",
    devDependencies: { "left-pad": "1.3.0", "right-pad": "1.0.0" },
  }),
  "patches/left-pad@1.3.0.patch": "--- a\n+++ b\n",
};

/** The key of the workspace `files` writes, with each of its files declared but `undeclared`. */
function key(files: Files, undeclared: readonly string[] = []): { text: string; error: string } {
  const dir = mkdtempSync(path.join(process.env.TEST_TMPDIR ?? "/tmp", "install-key-"));
  for (const [name, text] of Object.entries(files)) {
    mkdirSync(path.dirname(path.join(dir, name)), { recursive: true });
    writeFileSync(path.join(dir, name), text);
  }
  const declared = Object.keys(files).filter((name) => !undeclared.includes(name));
  const run = Bun.spawnSync([process.execPath, script, "key.json", ...declared], {
    cwd: dir,
    env: { ...process.env, BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" },
  });
  const error = run.stderr.toString();
  if (run.exitCode !== 0) return { text: "", error };
  return { text: readFileSync(path.join(dir, "key.json"), "utf8"), error };
}

/** BASE with the manifest at `name` replaced by `edit` of its fields. */
function editManifest(name: string, edit: (fields: Record<string, unknown>) => void): Files {
  const fields = JSON.parse(BASE[name] as string) as Record<string, unknown>;
  edit(fields);
  return { ...BASE, [name]: JSON.stringify(fields) };
}

const base = key(BASE);

test("the key of the base workspace is written", () => {
  expect(base.error).toBe("");
  expect(JSON.parse(base.text).lock).toMatch(/^[0-9a-f]{64}$/);
});

// The manifest fields install-key.ts leaves out of the key (NOT_INSTALLED), each set on a
// workspace manifest.
const NOT_INSTALLED = [
  "//",
  "author",
  "bugs",
  "contributors",
  "cpu",
  "description",
  "engines",
  "exports",
  "files",
  "funding",
  "homepage",
  "imports",
  "keywords",
  "legion",
  "libc",
  "license",
  "main",
  "module",
  "omp",
  "os",
  "private",
  "publishConfig",
  "repository",
  "scripts",
  "sideEffects",
  "type",
  "types",
  "version",
];

test.each([
  ...NOT_INSTALLED.map((field): [string, Files] => [
    `a workspace manifest's ${field}`,
    editManifest("packages/a/package.json", (m) => {
      m[field] = field === "version" ? "9.9.9" : { probe: "1.0.0" };
    }),
  ]),
  [
    "a script of a workspace",
    editManifest("packages/a/package.json", (m) => {
      (m.scripts as Record<string, string>).probe = "echo";
    }),
  ],
  [
    "a note of the root",
    editManifest("package.json", (m) => {
      m["//"] = ["a note"];
    }),
  ],
  [
    "the order of a manifest's keys, at every depth",
    editManifest("packages/b/package.json", (m) => {
      const devDependencies = m.devDependencies as Record<string, string>;
      const name = m.name;
      delete m.devDependencies;
      delete m.name;
      m.devDependencies = Object.fromEntries(Object.entries(devDependencies).reverse());
      m.name = name;
    }),
  ],
])("%s leaves the key as it was", (_, files) => {
  expect(key(files).text).toBe(base.text);
});

// Manifest fields an install reads, each set on a workspace manifest: the ones a resolution or a
// link reads, those Bun's linker reads that npm's do not (nativeDependencies, packageExtensions,
// directories.bin, installConfig), and a field no install has heard of, which the key holds too.
const INSTALL_FIELDS = [
  "bin",
  "catalog",
  "catalogs",
  "dependencies",
  "devDependencies",
  "directories",
  "ignoreScripts",
  "installConfig",
  "name",
  "nativeDependencies",
  "optionalDependencies",
  "overrides",
  "packageExtensions",
  "patchedDependencies",
  "peerDependencies",
  "peerDependenciesMeta",
  "resolutions",
  "trustedDependencies",
  "workspaces",
  "aFieldNoInstallHasHeardOf",
];

test.each([
  ["bun.lock", { ...BASE, "bun.lock": '{ "lockfileVersion": 2 }\n' }],
  ["the Bun version", { ...BASE, ".bun-version": "1.4.5\n" }],
  [
    "a dependency already listed",
    editManifest("packages/b/package.json", (m) => {
      (m.devDependencies as Record<string, string>)["right-pad"] = "1.0.1";
    }),
  ],
  ...INSTALL_FIELDS.map((field): [string, Files] => [
    `a workspace manifest's ${field}`,
    editManifest("packages/b/package.json", (m) => {
      m[field] = field === "name" ? "@w/renamed" : { probe: "1.0.0" };
    }),
  ]),
  // Each changes the .bin links of a real frozen install of this repository with bun.lock as it
  // was (esbuild's native binary, or its JavaScript wrapper): a key without it served a stale run.
  [
    "the root's nativeDependencies",
    editManifest("package.json", (m) => {
      m.nativeDependencies = [];
    }),
  ],
  [
    "the root's ignoreScripts",
    editManifest("package.json", (m) => {
      m.ignoreScripts = ["esbuild"];
    }),
  ],
  ["a patch's bytes", { ...BASE, "patches/left-pad@1.3.0.patch": "--- a\n+++ c\n" }],
  ["a file: tarball's bytes", { ...BASE, "packages/a/sdk.tgz": "other tarball bytes" }],
])("a change to %s changes the key", (_, files) => {
  const changed = key(files);
  expect(changed.error).toBe("");
  expect(changed.text).not.toBe(base.text);
});

test("a read of an input the arguments do not declare fails", () => {
  const refused = key(BASE, ["bun.lock"]);
  expect(refused.text).toBe("");
  expect(refused.error).toContain("bun.lock is no declared input");
});
