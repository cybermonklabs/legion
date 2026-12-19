import { beforeAll, describe, expect, test } from "bun:test";
import {
  copyFileSync,
  mkdirSync,
  readFileSync,
  rmSync,
  statSync,
  symlinkSync,
  utimesSync,
} from "node:fs";
import { join, resolve } from "node:path";
import { DERIVED, edit, fixtureSuite, write } from "../../../scripts/contracts/fixture";

// Each row runs a real `bun test` in a scratch copy of the generated fixture tree
// (scripts/contracts/fixture.ts) whose bunfig.toml names this directory's stamp-preload.ts, copied
// in at its own path beside the stamp and register modules it reads, as the repository's
// bunfig.toml files name it. Each plants one change after `bun run contracts` wrote the tree and
// reads what the run says. The rows under Node run a Vite build by `node` with the plugin the
// dashboard's vite.config.ts runs, `contractsFreshPlugin` of the copied contracts-stamp.ts.

const scripts = import.meta.dir;
const vite = resolve(scripts, "../../dispatch/node_modules/vite/bin/vite.js");

// A package that embeds a directory, so a file added under it is a file the compile reads.
const EMBEDDED_DIRECTORY = {
  "gomod/pages/static.go":
    'package pages\n\nimport "embed"\n\n//go:embed static\nvar Static embed.FS\n',
  "gomod/pages/static/a.txt": "a\n",
};

const CHECKED = {
  "bunfig.toml": '[test]\npreload = ["./packages/contracts/scripts/stamp-preload.ts"]\n',
  "ok.test.ts":
    'import { expect, test } from "bun:test";\n\ntest("runs", () => expect(1).toBe(1));\n',
  "vite.config.ts": `import { fileURLToPath } from "node:url";
import { contractsFreshPlugin } from "./packages/contracts/scripts/contracts-stamp";

export default {
  logLevel: "error",
  plugins: [contractsFreshPlugin(fileURLToPath(new URL(".", import.meta.url)))],
};
`,
  "index.html": '<!doctype html>\n<script type="module" src="./main.js"></script>\n',
  "main.js": "document.title = 'fixture';\n",
};

const suite = fixtureSuite("contracts-preload", { ...EMBEDDED_DIRECTORY, ...CHECKED });

beforeAll(() => {
  for (const file of ["stamp-preload.ts", "contracts-stamp.ts", "contracts-register.ts"]) {
    copyFileSync(join(scripts, file), join(suite.base, "packages/contracts/scripts", file));
  }
  symlinkSync(
    resolve(scripts, "../node_modules"),
    join(suite.base, "packages/contracts/node_modules")
  );
}, 120_000);

function bunTest(root: string, env = process.env) {
  const done = Bun.spawnSync({
    cmd: [process.execPath, "test", "./ok.test.ts"],
    cwd: root,
    env,
    stdout: "pipe",
    stderr: "pipe",
  });
  return { exitCode: done.exitCode, output: `${done.stdout}${done.stderr}` };
}

function nodeViteBuild(root: string) {
  const node = Bun.which("node");
  if (node === null) throw new Error("node is not on PATH: the Node rows cannot run");
  const done = Bun.spawnSync({
    cmd: [node, vite, "build", "--config", "vite.config.ts"],
    cwd: root,
    stdout: "pipe",
    stderr: "pipe",
  });
  return { exitCode: done.exitCode, output: `${done.stdout}${done.stderr}` };
}

/** Asserts the run failed at once, naming the command and each of `named`. */
function failsNaming(done: { exitCode: number; output: string }, ...named: string[]) {
  expect(done.exitCode).not.toBe(0);
  expect(done.output).toContain("bun run contracts");
  for (const name of named) expect(done.output).toContain(name);
  expect(done.output).not.toContain("1 pass");
}

describe("the stamp preload, under bun test", () => {
  test("a fresh stamp passes", () => {
    const done = bunTest(suite.copy());
    expect(done.output).toContain("1 pass");
    expect(done.exitCode).toBe(0);
  }, 120_000);

  test("a fresh artifact stamp passes without Go or Bun on PATH", () => {
    const done = bunTest(suite.copy(), { ...process.env, PATH: suite.scratch() });
    expect(done.output).toContain("1 pass");
    expect(done.exitCode).toBe(0);
  }, 120_000);

  test("a missing stamp fails, naming the stamp and each missing registered output", () => {
    const root = suite.copy();
    rmSync(join(root, "packages/contracts/generated/stamp.json"));
    rmSync(join(root, DERIVED));
    failsNaming(
      bunTest(root),
      "missing packages/contracts/generated/stamp.json",
      `missing ${DERIVED}`
    );
  }, 120_000);

  for (const row of [
    { name: "an old stamp", patch: { version: 1 } },
    { name: "an invalid timestamp", patch: { written_at_ns: "not nanoseconds" } },
    { name: "an incomplete file record", patch: { files: { [DERIVED]: {} } } },
    { name: "missing recorded outputs", patch: { files: {} } },
    { name: "missing recorded listings", patch: { listings: {} } },
  ]) {
    test(`${row.name} fails, naming the generation command`, () => {
      const root = suite.copy();
      const path = "packages/contracts/generated/stamp.json";
      write(
        root,
        path,
        JSON.stringify({ ...JSON.parse(readFileSync(join(root, path), "utf8")), ...row.patch })
      );
      failsNaming(bunTest(root));
      const regenerated = suite.run(root, []);
      expect(regenerated.stderr).toBe("");
      expect(regenerated.exitCode).toBe(0);
      expect(bunTest(root).exitCode).toBe(0);
    }, 120_000);
  }

  test("a compiler configuration added after generation fails before running a test", () => {
    const root = suite.copy();
    write(root, "packages/contracts/scripts/tsconfig.json", "{}\n");
    failsNaming(bunTest(root), "changed listing of packages/contracts/scripts");
  }, 120_000);

  test("a registered output deleted while the stamp is kept fails, naming it", () => {
    const root = suite.copy();
    rmSync(join(root, DERIVED));
    failsNaming(bunTest(root), `missing ${DERIVED}`);
  }, 120_000);

  // The stamp records each output it wrote as well as each input, so an output that no longer
  // holds what the run wrote is stale too: a hand edit, or a file another checkout's run left.
  test("a registered output edited after the run fails, naming it", () => {
    const root = suite.copy();
    write(root, DERIVED, '{"sign":"edited"}\n');
    failsNaming(bunTest(root), `changed ${DERIVED}`);
  }, 120_000);

  test("a register source edited after the run fails, naming it", () => {
    const root = suite.copy();
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    failsNaming(bunTest(root), "changed packages/contracts/src/consts.ts");
  }, 120_000);

  // The stamp holds what the check reads of the register, so while the register is the one it
  // records the check reads that and parses no register file. An edit of the register is read
  // from the register itself: the output the edit adds is named as missing and unrecorded.
  test("a register file edited after the run fails, naming it and the output it now registers", () => {
    const root = suite.copy();
    const added = "packages/contracts/generated/fixture-doc/added.json";
    edit(
      root,
      "contracts/register/fixture-doc.yaml",
      `      - {path: ${DERIVED}}\n`,
      `      - {path: ${DERIVED}}\n      - {path: ${added}}\n`
    );
    failsNaming(
      bunTest(root),
      "changed contracts/register/fixture-doc.yaml",
      `missing ${added}`,
      `unrecorded ${added}`
    );
  }, 120_000);

  test("a file an input glob of the unchanged register matches, added after the run, fails, naming it as new", () => {
    const root = suite.copy();
    edit(
      root,
      "contracts/register/fixture-doc.yaml",
      "paths: [doc/emitted.json]}",
      'paths: [doc/emitted.json, "fixture-inputs/*.json"]}'
    );
    write(root, "fixture-inputs/a.json", "{}\n");
    const written = suite.run(root, []);
    expect(written.stderr).toBe("");
    expect(written.exitCode).toBe(0);
    expect(bunTest(root).exitCode).toBe(0);
    write(root, "fixture-inputs/b.json", "{}\n");
    failsNaming(bunTest(root), "new fixture-inputs/b.json");
  }, 120_000);

  test("a Go file of the emitter's compile edited after the run fails, naming it", () => {
    const root = suite.copy();
    edit(root, "gomod/cmd/emit/main.go", "func main() {", "func main() { // edited");
    failsNaming(bunTest(root), "changed gomod/cmd/emit/main.go");
  }, 120_000);

  test("a file the compile embeds edited after the run fails, naming it", () => {
    const root = suite.copy();
    edit(root, "gomod/pages/pages.json", '"/a"', '"/b"');
    failsNaming(bunTest(root), "changed gomod/pages/pages.json");
  }, 120_000);

  test("a Go file added to a package of the compile fails, naming its directory", () => {
    const root = suite.copy();
    write(root, "gomod/pages/zz_added.go", "package pages\n\nconst Added = 1\n");
    failsNaming(bunTest(root), "changed listing of gomod/pages");
  }, 120_000);

  test("a file added under an embedded directory fails, naming the directory", () => {
    const root = suite.copy();
    write(root, "gomod/pages/static/b.txt", "b\n");
    failsNaming(bunTest(root), "changed listing of gomod/pages/static");
  }, 120_000);

  // The edit keeps the size, and the file's times are set back to the run's: only the inode's
  // change time, which no call sets back, shows the file was written.
  test("a same-size edit with its modification time restored fails, naming it", () => {
    const root = suite.copy();
    const path = join(root, "packages/contracts/src/consts.ts");
    const before = statSync(path);
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"Z"');
    utimesSync(path, before.atime, before.mtime);
    expect(statSync(path).size).toBe(before.size);
    expect(statSync(path).mtimeMs).toBe(before.mtimeMs);
    failsNaming(bunTest(root), "changed packages/contracts/src/consts.ts");
  }, 120_000);

  // A step that starts a TypeScript script it declares only as an input path, with no
  // ts_closure: an edit of a module that script imports is an edit of an input.
  test("a module imported by a script a step declares only as an input fails, naming it", () => {
    const root = suite.copy();
    write(
      root,
      "packages/contracts/scripts/derive-sign.ts",
      "export const pick = (document: { sign: string }) => document.sign;\n"
    );
    edit(
      root,
      "packages/contracts/scripts/gen-api.ts",
      'import { dirname, join } from "node:path";',
      'import { dirname, join } from "node:path";\nimport { pick } from "./derive-sign";'
    );
    edit(
      root,
      "packages/contracts/scripts/gen-api.ts",
      "sign: document.sign",
      "sign: pick(document)"
    );
    edit(
      root,
      "contracts/register/fixture-doc.yaml",
      "inputs: {ts_closure: packages/contracts/scripts/gen-api.ts, paths: [doc/emitted.json]}",
      "inputs: {paths: [doc/emitted.json, packages/contracts/scripts/gen-api.ts]}"
    );
    const written = suite.run(root, []);
    expect(written.stderr).toBe("");
    expect(written.exitCode).toBe(0);
    expect(bunTest(root).exitCode).toBe(0);
    edit(
      root,
      "packages/contracts/scripts/derive-sign.ts",
      "document.sign",
      "document.sign.trim()"
    );
    failsNaming(bunTest(root), "changed packages/contracts/scripts/derive-sign.ts");
  }, 120_000);

  // A generator that imports a workspace package by its name, laid out as `bun install` lays out
  // the repository's (node_modules/@legion/contracts -> ../../packages/contracts, an exports map
  // with a bun condition), and an installed package, a real directory under node_modules. An edit
  // of the workspace package's source is an edit of an input; an edit of the installed package is
  // not, since bun.lock and the pins in package.json stand for it.
  test("a workspace package a generator imports by name is an input; an installed package is not", () => {
    const root = suite.copy();
    write(
      root,
      "packages/shared/package.json",
      `${JSON.stringify({ name: "@fixture/shared", exports: { ".": { types: "./src/index.ts", bun: "./src/index.ts", default: "./dist/index.js" } } }, null, 2)}\n`
    );
    write(root, "packages/shared/src/index.ts", 'export { pick } from "./pick";\n');
    write(
      root,
      "packages/shared/src/pick.ts",
      "export const pick = (document: { sign: string }) => document.sign;\n"
    );
    mkdirSync(join(root, "node_modules/@fixture"), { recursive: true });
    symlinkSync("../../packages/shared", join(root, "node_modules/@fixture/shared"));
    write(
      root,
      "node_modules/fixture-installed/package.json",
      `${JSON.stringify({ name: "fixture-installed", version: "1.0.0", main: "index.js" }, null, 2)}\n`
    );
    write(root, "node_modules/fixture-installed/index.js", "export const same = (text) => text;\n");
    edit(
      root,
      "packages/contracts/scripts/gen-api.ts",
      'import { dirname, join } from "node:path";',
      'import { dirname, join } from "node:path";\nimport { pick } from "@fixture/shared";\nimport { same } from "fixture-installed";'
    );
    edit(
      root,
      "packages/contracts/scripts/gen-api.ts",
      "sign: document.sign",
      "sign: same(pick(document))"
    );
    const written = suite.run(root, []);
    expect(written.stderr).toBe("");
    expect(written.exitCode).toBe(0);
    const recorded = Object.keys(
      JSON.parse(readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8")).files
    );
    expect(recorded).toEqual(
      expect.arrayContaining([
        "packages/shared/src/index.ts",
        "packages/shared/src/pick.ts",
        "packages/shared/package.json",
      ])
    );
    expect(recorded.filter((path) => path.includes("node_modules"))).toEqual([]);
    expect(bunTest(root).output).toContain("1 pass");
    edit(root, "node_modules/fixture-installed/index.js", "=> text", "=> text.trim()");
    const installedEdited = bunTest(root);
    expect(installedEdited.output).toContain("1 pass");
    expect(installedEdited.exitCode).toBe(0);
    edit(root, "packages/shared/src/pick.ts", "document.sign", "document.sign.trim()");
    failsNaming(bunTest(root), "changed packages/shared/src/pick.ts");
    expect(suite.run(root, []).exitCode).toBe(0);
    expect(bunTest(root).exitCode).toBe(0);
  }, 120_000);
});

describe("the same check, under Node through a Vite build", () => {
  test("a fresh stamp builds", () => {
    const root = suite.copy();
    const done = nodeViteBuild(root);
    expect(done.output).not.toContain("bun run contracts");
    expect(done.exitCode).toBe(0);
    expect(readFileSync(join(root, "dist/index.html"), "utf8")).toContain("<script");
  }, 120_000);

  // What the dashboard's `build:web` meets when its `bun run contracts` prefix is gone and the
  // tree holds no output: the build fails before Vite reads a module.
  test("a missing stamp and output fail the build, naming each", () => {
    const root = suite.copy();
    rmSync(join(root, "packages/contracts/generated"), { recursive: true });
    failsNaming(
      nodeViteBuild(root),
      "missing packages/contracts/generated/stamp.json",
      `missing ${DERIVED}`
    );
  }, 120_000);

  test("a Go file added to a package of the compile fails, naming its directory", () => {
    const root = suite.copy();
    write(root, "gomod/pages/zz_added.go", "package pages\n\nconst Added = 1\n");
    failsNaming(nodeViteBuild(root), "changed listing of gomod/pages");
  }, 120_000);

  test("a file added under an embedded directory fails, naming the directory", () => {
    const root = suite.copy();
    write(root, "gomod/pages/static/b.txt", "b\n");
    failsNaming(nodeViteBuild(root), "changed listing of gomod/pages/static");
  }, 120_000);
});
