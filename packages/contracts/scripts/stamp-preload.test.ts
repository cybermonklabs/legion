import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import {
  copyFileSync,
  cpSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  statSync,
  symlinkSync,
  utimesSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { DERIVED, edit, generatedTree, run, write } from "../../../scripts/contracts-fixture";

// Each row runs a real `bun test` in a scratch copy of the generated fixture tree
// (scripts/contracts-fixture.ts) whose bunfig.toml names this directory's stamp-preload.ts, copied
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

let base = "";
const scratch: string[] = [];

beforeAll(() => {
  base = generatedTree(EMBEDDED_DIRECTORY);
  scratch.push(base);
  for (const file of ["stamp-preload.ts", "contracts-stamp.ts", "contracts-register.ts"]) {
    copyFileSync(join(scripts, file), join(base, "packages/contracts/scripts", file));
  }
  symlinkSync(resolve(scripts, "../node_modules"), join(base, "packages/contracts/node_modules"));
  for (const [path, text] of Object.entries(CHECKED)) write(base, path, text);
}, 120_000);

afterAll(() => {
  for (const root of scratch) rmSync(root, { force: true, recursive: true });
});

/** A copy of the checked tree, with file times kept. */
function copy(): string {
  const root = mkdtempSync(join(tmpdir(), "contracts-preload-"));
  scratch.push(root);
  cpSync(base, root, { recursive: true, preserveTimestamps: true });
  return root;
}

function bunTest(root: string) {
  const done = Bun.spawnSync({
    cmd: [process.execPath, "test", "./ok.test.ts"],
    cwd: root,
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
    const done = bunTest(copy());
    expect(done.output).toContain("1 pass");
    expect(done.exitCode).toBe(0);
  }, 120_000);

  test("a missing stamp fails, naming the stamp and each missing registered output", () => {
    const root = copy();
    rmSync(join(root, "packages/contracts/generated/stamp.json"));
    rmSync(join(root, DERIVED));
    failsNaming(
      bunTest(root),
      "missing packages/contracts/generated/stamp.json",
      `missing ${DERIVED}`
    );
  }, 120_000);

  test("a registered output deleted while the stamp is kept fails, naming it", () => {
    const root = copy();
    rmSync(join(root, DERIVED));
    failsNaming(bunTest(root), `missing ${DERIVED}`);
  }, 120_000);

  test("a register source edited after the run fails, naming it", () => {
    const root = copy();
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    failsNaming(bunTest(root), "changed packages/contracts/src/consts.ts");
  }, 120_000);

  test("a Go file of the emitter's compile edited after the run fails, naming it", () => {
    const root = copy();
    edit(root, "gomod/cmd/emit/main.go", "func main() {", "func main() { // edited");
    failsNaming(bunTest(root), "changed gomod/cmd/emit/main.go");
  }, 120_000);

  test("a file the compile embeds edited after the run fails, naming it", () => {
    const root = copy();
    edit(root, "gomod/pages/pages.json", '"/a"', '"/b"');
    failsNaming(bunTest(root), "changed gomod/pages/pages.json");
  }, 120_000);

  test("a Go file added to a package of the compile fails, naming its directory", () => {
    const root = copy();
    write(root, "gomod/pages/zz_added.go", "package pages\n\nconst Added = 1\n");
    failsNaming(bunTest(root), "changed listing of gomod/pages");
  }, 120_000);

  test("a file added under an embedded directory fails, naming the directory", () => {
    const root = copy();
    write(root, "gomod/pages/static/b.txt", "b\n");
    failsNaming(bunTest(root), "changed listing of gomod/pages/static");
  }, 120_000);

  // The edit keeps the size, and the file's times are set back to the run's: only the inode's
  // change time, which no call sets back, shows the file was written.
  test("a same-size edit with its modification time restored fails, naming it", () => {
    const root = copy();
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
    const root = copy();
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
    const written = run(root, []);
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
});

describe("the same check, under Node through a Vite build", () => {
  test("a fresh stamp builds", () => {
    const root = copy();
    const done = nodeViteBuild(root);
    expect(done.output).not.toContain("bun run contracts");
    expect(done.exitCode).toBe(0);
    expect(readFileSync(join(root, "dist/index.html"), "utf8")).toContain("<script");
  }, 120_000);

  test("a Go file added to a package of the compile fails, naming its directory", () => {
    const root = copy();
    write(root, "gomod/pages/zz_added.go", "package pages\n\nconst Added = 1\n");
    failsNaming(nodeViteBuild(root), "changed listing of gomod/pages");
  }, 120_000);

  test("a file added under an embedded directory fails, naming the directory", () => {
    const root = copy();
    write(root, "gomod/pages/static/b.txt", "b\n");
    failsNaming(nodeViteBuild(root), "changed listing of gomod/pages/static");
  }, 120_000);
});
