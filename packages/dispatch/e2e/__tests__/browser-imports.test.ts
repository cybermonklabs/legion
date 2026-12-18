import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";
import {
  type ClosureRequest,
  dependencies,
  groupClosure,
  groupInputs,
  listenerRoots,
  moduleClosure,
  resolveModule,
  stubRoot,
  writeGroupInputs,
} from "../browser-imports";

const sources: Record<string, string> = {
  "/e2e/row.e2e.ts": `import './side'; export { x } from './middle.js';
    const a = import('./lazy'); const b = require('./dir');`,
  "/e2e/side.ts": "export const s = 1;",
  "/e2e/middle.ts": `export * from './leaf';`,
  "/e2e/leaf.tsx": "export const leaf = 1;",
  "/e2e/lazy.mts": "export const lazy = 1;",
  "/e2e/dir/index.ts": "export const value = 1;",
};
const read = (path: string) => sources[path];

test("the graph includes each transitive static, side-effect, dynamic, and require import", () => {
  expect(moduleClosure(["/e2e/row.e2e.ts"], read)).toEqual([
    "/e2e/dir/index.ts",
    "/e2e/lazy.mts",
    "/e2e/leaf.tsx",
    "/e2e/middle.ts",
    "/e2e/row.e2e.ts",
    "/e2e/side.ts",
  ]);
});

test("relative JavaScript specifiers resolve to TypeScript sources before JavaScript", () => {
  expect(resolveModule("./middle.js", "/e2e/row.e2e.ts", read)).toBe("/e2e/middle.ts");
});

test("the workspace alias contributes the referenced e2e module", () => {
  const readAlias = (path: string) =>
    path === "/e2e/alias.e2e.ts" ? `import { s } from '@legion/dispatch-e2e/side';` : read(path);
  expect(moduleClosure(["/e2e/alias.e2e.ts"], readAlias, new Map(), "/e2e")).toEqual([
    "/e2e/alias.e2e.ts",
    "/e2e/side.ts",
  ]);
});

test("missing relative imports and unknown dynamic paths fail closed", () => {
  expect(() =>
    moduleClosure(["/e2e/broken.ts"], (path) =>
      path === "/e2e/broken.ts" ? `import './missing'` : undefined
    )
  ).toThrow("./missing");
  expect(() => dependencies("const x = import(name)", "/e2e/broken.ts")).toThrow("dynamic");
  expect(() => dependencies("const x = require(name)", "/e2e/broken.ts")).toThrow("dynamic");
});

test("Playwright setup, teardown and reporter paths are module roots", () => {
  expect(
    dependencies(
      `const config = {
    globalSetup: new URL("./setup.ts", import.meta.url),
    globalTeardown: "./teardown.ts",
    reporter: [["./reporter.ts"]],
  };`,
      "/e2e/playwright.config.ts"
    )
  ).toEqual(["./setup.ts", "./teardown.ts", "./reporter.ts"]);
});

test("a computed import is accepted only in a callback Playwright runs in the browser", () => {
  // Any helper name and any variable name: the boundary is the evaluate callback.
  expect(
    dependencies(
      "async function anyName(page) { return page.evaluate(async () => { for (const u of urls) await import(u); }); }",
      "/e2e/any.e2e.ts"
    )
  ).toEqual([]);
  expect(
    dependencies(
      "const h = await page.evaluateHandle(function () { return import(u); });",
      "/e2e/any.e2e.ts"
    )
  ).toEqual([]);
  // The second argument of evaluate is computed in this process.
  expect(() => dependencies("page.evaluate((x) => x, import(name))", "/e2e/any.e2e.ts")).toThrow(
    "dynamic"
  );
  // A require inside the callback is still refused.
  expect(() => dependencies("page.evaluate(() => require(name))", "/e2e/any.e2e.ts")).toThrow(
    "dynamic"
  );
  // A callback of any other method runs in this process.
  expect(() => dependencies("items.map(() => import(name))", "/e2e/any.e2e.ts")).toThrow("dynamic");
});

test("listener and static-server command roots follow their launch declarations", () => {
  expect(
    listenerRoots(
      `const a = ["bun", script("fake.ts")]; const b = ["bash", script("run.sh")];`,
      "/e2e/harness-listeners.ts"
    )
  ).toEqual(["./fake.ts"]);
  expect(() =>
    listenerRoots(`const row = { argv: ["bun", unknown] };`, "/e2e/harness-listeners.ts")
  ).toThrow("argv");
  expect(
    stubRoot(
      `const config = { webServer: { command: "bun e2e/stub/static-server.ts" } };`,
      "/e2e/playwright.config.ts"
    )
  ).toBe("e2e/stub/static-server.ts");
  expect(() =>
    stubRoot(
      `const config = { webServer: { command: commandFromEnv } };`,
      "/e2e/playwright.config.ts"
    )
  ).toThrow("command");
});

test("module URLs, script helpers and createRequire load local process sources", () => {
  expect(
    dependencies(
      `const x = new URL("./engine.ts", import.meta.url);
    const y = script("proxy.ts"); createRequire(import.meta.url)("./preload.cjs");`,
      "/e2e/caller.ts"
    )
  ).toEqual(["./engine.ts", "./proxy.ts", "./preload.cjs"]);
});

test("comments and strings do not become imports", () => {
  expect(dependencies(`// import './no'\nconst text = "require('./no')";`, "/e2e/row.ts")).toEqual(
    []
  );
});

/** A package with two specs, a stub static server and a real-stack listener, as a group's action
 *  sees it: each file from the root. */
const harness: Record<string, string> = {
  "p/e2e/playwright.config.ts": `const config = { globalSetup: "./setup.ts",
    webServer: { command: "bun e2e/stub/static-server.ts" } };`,
  "p/e2e/setup.ts": "export default () => {};",
  "p/e2e/stub/static-server.ts": "export const serve = 1;",
  "p/e2e/harness-listeners.ts": `const row = { argv: ["bun", script("fake.ts")] };`,
  "p/e2e/fake.ts": "export const fake = 1;",
  "p/e2e/a.e2e.ts": `import './shared';`,
  "p/e2e/b.e2e.ts": `import './only-b';`,
  "p/e2e/shared.ts": "export const shared = 1;",
  "p/e2e/only-b.ts": "export const onlyB = 1;",
  "p/e2e/fixtures/a.json": "{}",
  "p/e2e/fixtures/b.json": "{}",
};
const request: ClosureRequest = {
  directory: "p",
  stack: "stub",
  specs: ["e2e/a.e2e.ts"],
  reads: {
    "e2e/shared.ts": ["p/e2e/fixtures/a.json"],
    "e2e/only-b.ts": ["p/e2e/fixtures/b.json"],
  },
  files: Object.fromEntries(Object.keys(harness).map((path) => [path, path])),
  out: "out",
};

test("a group's closure holds its stack's roots, its specs and their imports, and no other spec's", () => {
  const read = (path: string) => harness[relative("/", path)];
  const [stub, real] = (["stub", "real"] as const).map((stack) =>
    groupClosure("/p/e2e", ["/p/e2e/a.e2e.ts"], stack, read).map((path) => relative("/p", path))
  );
  expect(stub).toEqual([
    "e2e/a.e2e.ts",
    "e2e/playwright.config.ts",
    "e2e/setup.ts",
    "e2e/shared.ts",
    "e2e/stub/static-server.ts",
  ]);
  expect(real).toEqual([
    "e2e/a.e2e.ts",
    "e2e/fake.ts",
    "e2e/playwright.config.ts",
    "e2e/setup.ts",
    "e2e/shared.ts",
  ]);
});

test("a group's inputs add what its modules read, and leave out what other modules read", () => {
  expect(groupInputs(request, "/", (path) => harness[relative("/", path)])).toEqual([
    "p/e2e/a.e2e.ts",
    "p/e2e/fixtures/a.json",
    "p/e2e/playwright.config.ts",
    "p/e2e/setup.ts",
    "p/e2e/shared.ts",
    "p/e2e/stub/static-server.ts",
  ]);
});

test("the action copies each input's declared bytes and fails on an import of a file it does not declare", () => {
  const root = mkdtempSync(join(tmpdir(), "browser-imports-"));
  // A generated input: declared under its path from the root, read from another path, as Bazel
  // gives an action a build output (bazel-out/...). The file at the declared path is not it.
  const generated = "bazel-out/bin/p/e2e/shared.ts";
  const sources: Record<string, string | Uint8Array> = {
    ...harness,
    "p/e2e/shared.ts": `import './missing';`,
    [generated]: `export const shared = "generated";`,
    // A read that is no UTF-8 text, as the fonts e2e/browser-reads.bzl lists are.
    "p/e2e/fixtures/a.bin": new Uint8Array([0xff, 0xfe, 0x00, 0x80]),
  };
  const action: ClosureRequest = {
    ...request,
    reads: { ...request.reads, "e2e/shared.ts": ["p/e2e/fixtures/a.bin", "p/e2e/fixtures/a.json"] },
    files: {
      ...request.files,
      "p/e2e/shared.ts": generated,
      "p/e2e/fixtures/a.bin": "p/e2e/fixtures/a.bin",
    },
  };
  try {
    for (const [path, bytes] of Object.entries(sources)) {
      mkdirSync(dirname(join(root, path)), { recursive: true });
      writeFileSync(join(root, path), bytes);
    }
    const expected = [
      "p/e2e/a.e2e.ts",
      "p/e2e/fixtures/a.bin",
      "p/e2e/fixtures/a.json",
      "p/e2e/playwright.config.ts",
      "p/e2e/setup.ts",
      "p/e2e/shared.ts",
      "p/e2e/stub/static-server.ts",
    ];
    expect(writeGroupInputs(action, root)).toEqual(expected);
    const out = join(root, "out");
    const copied = readdirSync(out, { recursive: true, withFileTypes: true })
      .filter((entry) => entry.isFile())
      .map((entry) => relative(out, join(entry.parentPath, entry.name)))
      .sort();
    expect(copied).toEqual(expected);
    for (const path of expected) {
      expect(readFileSync(join(out, path))).toEqual(
        readFileSync(join(root, String(action.files[path])))
      );
    }
    // shared.ts is on disk but not declared: the walk refuses it rather than reading it.
    const undeclared = Object.fromEntries(
      Object.entries(action.files).filter(([path]) => path !== "p/e2e/shared.ts")
    );
    expect(() => writeGroupInputs({ ...action, files: undeclared, out: "out2" }, root)).toThrow(
      "unresolved relative module ./shared"
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

/** A package of unit tests (stack "none"), its workspace package, and its preload. */
const unit: Record<string, string> = {
  "p/web/a.test.ts": `import { s } from '@w/lib/sub'; import type { T } from './types';
    import { fresh } from './timings.ts?one'; import './reads';`,
  "p/web/types.ts": "export type T = 1;",
  "p/web/timings.ts": "export const fresh = 1;",
  "p/web/reads.ts": `import { readFileSync } from "node:fs"; readFileSync("web/fixture.json");`,
  "p/web/preload.ts": "export {};",
  "lib/package.json": JSON.stringify({
    name: "@w/lib",
    exports: { "./sub": { bun: "./src/sub.ts" } },
  }),
  "lib/src/sub.ts": "export const s = 1;",
  "p/web/fixture.json": "{}",
};
const unitRequest: ClosureRequest = {
  directory: "p",
  stack: "none",
  specs: ["web/a.test.ts"],
  roots: ["web/preload.ts"],
  workspaces: { "@w/lib": "lib" },
  readers: ["web/reads.ts"],
  reads: { "web/reads.ts": ["p/web/fixture.json"] },
  files: {},
  out: "",
};
const readUnit = (path: string) => unit[relative("/", path)];

test("a unit group walks its preloads, workspace packages through their exports and queried files, and skips import type", () => {
  expect(groupInputs(unitRequest, "/", readUnit)).toEqual([
    "lib/package.json",
    "lib/src/sub.ts",
    "p/web/a.test.ts",
    "p/web/fixture.json",
    "p/web/preload.ts",
    "p/web/reads.ts",
    "p/web/timings.ts",
  ]);
  // A browser group's walk still names the module of an `import type`.
  expect(dependencies(`import type { T } from './types';`, "/e2e/a.e2e.ts")).toEqual(["./types"]);
});

test("a unit group refuses a module that reads files with no declared reads", () => {
  expect(() => groupInputs({ ...unitRequest, readers: [], reads: {} }, "/", readUnit)).toThrow(
    "web/reads.ts"
  );
});

test("a unit group walks the module a worker URL names, and that module's imports", () => {
  const withWorker: Record<string, string> = {
    ...unit,
    "p/web/a.test.ts": `import './engine';`,
    "p/web/engine.ts": `import type { Job } from './parse.worker';
      new Worker(new URL("./parse.worker.ts", import.meta.url));`,
    "p/web/parse.worker.ts": `import { rule } from './rule'; export type Job = 1;`,
    "p/web/rule.ts": "export const rule = 1;",
  };
  expect(groupInputs(unitRequest, "/", (path) => withWorker[relative("/", path)])).toEqual([
    "p/web/a.test.ts",
    "p/web/engine.ts",
    "p/web/parse.worker.ts",
    "p/web/preload.ts",
    "p/web/rule.ts",
  ]);
  // Without the URL rule (a browser group's walk of a module outside e2e/), the worker is no edge.
  expect(dependencies(withWorker["p/web/engine.ts"]!, "/p/web/engine.ts", false, false)).toEqual([
    "./parse.worker",
  ]);
});

test("a unit group walks the script a module runs by import.meta.dir and literals, and its imports", () => {
  const withChild: Record<string, string> = {
    ...unit,
    "p/web/a.test.ts": `import './spawner';`,
    "p/web/spawner.ts": `import { join } from "node:path";
      const SCRIPT = join(import.meta.dir, "child.ts"); Bun.spawnSync([process.execPath, SCRIPT]);`,
    "p/web/child.ts": `import { helper } from './helper'; helper();`,
    "p/web/helper.ts": "export function helper() {}",
  };
  const request = { ...unitRequest, readers: ["web/spawner.ts"], reads: { "web/spawner.ts": [] } };
  expect(groupInputs(request, "/", (path) => withChild[relative("/", path)])).toEqual([
    "p/web/a.test.ts",
    "p/web/child.ts",
    "p/web/helper.ts",
    "p/web/preload.ts",
    "p/web/spawner.ts",
  ]);
});

test("a declared reader that reads a file its declared reads do not name by a fixed path fails, naming both", () => {
  const more = (source: string) => (path: string) =>
    relative("/", path) === "p/web/reads.ts" ? source : readUnit(path);
  const extra = `import { readFileSync } from "node:fs"; readFileSync("web/fixture.json");
    readFileSync(new URL("./b.json", import.meta.url));`;
  expect(() => groupInputs(unitRequest, "/", more(extra))).toThrow(
    "web/reads.ts reads p/web/b.json"
  );
  const joined = `import { readFileSync } from "node:fs";
    readFileSync(join(import.meta.dir, "fixtures", "c.json"));`;
  expect(() => groupInputs(unitRequest, "/", more(joined))).toThrow(
    "web/reads.ts reads p/web/fixtures/c.json"
  );
  // Declared, the same read passes and its file joins the inputs.
  const declared = {
    ...unitRequest,
    reads: { "web/reads.ts": ["p/web/fixture.json", "p/web/b.json"] },
  };
  expect(groupInputs(declared, "/", more(extra))).toContain("p/web/b.json");
});

test("a directory a module lists is held only with every file of it declared; one that roots a fixed path needs that file", () => {
  const more = (source: string) => (path: string) =>
    relative("/", path) === "p/web/reads.ts" ? source : readUnit(path);
  // The action holds two files in the directory the module lists.
  const files = { "p/web/data/a.json": "x", "p/web/data/b.json": "x" };
  const lists = `import { readdirSync } from "node:fs";
    const DATA = new URL("./data/", import.meta.url); readdirSync(DATA);`;
  const oneDeclared = {
    ...unitRequest,
    files,
    reads: { "web/reads.ts": ["p/web/fixture.json", "p/web/data/a.json"] },
  };
  expect(() => groupInputs(oneDeclared, "/", more(lists))).toThrow(
    "web/reads.ts lists p/web/data, and its entry names not p/web/data/b.json"
  );
  const allDeclared = {
    ...oneDeclared,
    reads: { "web/reads.ts": ["p/web/fixture.json", "p/web/data/a.json", "p/web/data/b.json"] },
  };
  expect(groupInputs(allDeclared, "/", more(lists))).toContain("p/web/data/b.json");
  // A Glob's scan of the directory is a listing too.
  const scans = `import { Glob } from "bun";
    new Glob("*.json").scanSync({ cwd: join(import.meta.dir, "data") });`;
  expect(() => groupInputs(oneDeclared, "/", more(scans))).toThrow("web/reads.ts lists p/web/data");
  // The same directory only rooting one fixed path passes with that one file declared.
  const roots = `import { readFileSync } from "node:fs";
    const DATA = join(import.meta.dir, "data"); readFileSync(join(DATA, "a.json"));`;
  expect(groupInputs(oneDeclared, "/", more(roots))).toContain("p/web/data/a.json");
  // A listing names the directory's subdirectories too, so every file below it counts, at any
  // depth (Quality10500's case: data/deeper/c.json added beside a, b changes a one-level listing).
  const nested = { ...oneDeclared, files: { ...files, "p/web/data/deeper/c.json": "x" } };
  const allTop = {
    ...nested,
    reads: { "web/reads.ts": ["p/web/fixture.json", "p/web/data/a.json", "p/web/data/b.json"] },
  };
  expect(() => groupInputs(allTop, "/", more(lists))).toThrow(
    "web/reads.ts lists p/web/data, and its entry names not p/web/data/deeper/c.json"
  );
  const withChild = {
    ...nested,
    reads: {
      "web/reads.ts": [
        "p/web/fixture.json",
        "p/web/data/a.json",
        "p/web/data/b.json",
        "p/web/data/deeper/c.json",
      ],
    },
  };
  expect(groupInputs(withChild, "/", more(lists))).toContain("p/web/data/deeper/c.json");
});

test("a fixed directory with a computed part below it is held as a listing of that directory", () => {
  const more = (source: string) => (path: string) =>
    relative("/", path) === "p/web/reads.ts" ? source : readUnit(path);
  const files = { "p/web/data/a.json": "x", "p/web/data/b.json": "x" };
  // tiles.test.ts's shape: readFileSync(join(FIXTURES, name)), name computed.
  const computed = `import { readFileSync } from "node:fs";
    const DATA = join(import.meta.dir, "data");
    export const load = (name: string) => readFileSync(join(DATA, name), "utf8");`;
  const oneDeclared = {
    ...unitRequest,
    files,
    reads: { "web/reads.ts": ["p/web/data/a.json"] },
  };
  expect(() => groupInputs(oneDeclared, "/", more(computed))).toThrow(
    "web/reads.ts lists p/web/data, and its entry names not p/web/data/b.json"
  );
  const bothDeclared = {
    ...oneDeclared,
    reads: { "web/reads.ts": ["p/web/data/a.json", "p/web/data/b.json"] },
  };
  expect(groupInputs(bothDeclared, "/", more(computed))).toContain("p/web/data/b.json");
  // A template URL with a fixed head names a file below the head's directory alike.
  const template = `import { readFileSync } from "node:fs";
    export const load = (name: string) => readFileSync(new URL(\`./data/\${name}.json\`, import.meta.url));`;
  expect(() => groupInputs(oneDeclared, "/", more(template))).toThrow(
    "web/reads.ts lists p/web/data"
  );
});

test("a module with an entry may give a file call no path the walk cannot resolve, but where its entry is the whole lane", () => {
  const more = (source: string) => (path: string) =>
    relative("/", path) === "p/web/reads.ts" ? source : readUnit(path);
  const files = { "p/web/fixture.json": "x", "p/web/data/a.json": "x" };
  // Deep10500's case in its last form: the path comes in from outside the module.
  const variable = `import { readFileSync } from "node:fs";
    export const load = (path: string) => readFileSync(path, "utf8");`;
  const declared = { ...unitRequest, files };
  expect(() => groupInputs(declared, "/", more(variable))).toThrow(
    "a path the walk cannot resolve"
  );
  // A module whose entry is every file the action holds may read any of them.
  const wholeLane = { ...declared, reads: { "web/reads.ts": Object.keys(files) } };
  expect(groupInputs(wholeLane, "/", more(variable))).toContain("p/web/data/a.json");
});

test("a path the environment gives is unresolved: a module with an entry may not give it a file call", () => {
  const more = (source: string) => (path: string) =>
    relative("/", path) === "p/web/reads.ts" ? source : readUnit(path);
  // Quality10500's and Deep10500's case: FIXTURE_PATH may name a file of the tree.
  const fromEnv = `import { existsSync, readFileSync } from "node:fs";
    const fixture = process.env.FIXTURE_PATH!; if (existsSync(fixture)) readFileSync(fixture);`;
  expect(() => groupInputs(unitRequest, "/", more(fromEnv))).toThrow(
    "a path the walk cannot resolve"
  );
  expect(groupInputs({ ...unitRequest, outside: ["web/reads.ts"] }, "/", more(fromEnv))).toContain(
    "p/web/reads.ts"
  );
});

test("a resolve call's relative specifier names a path of the tree, held to the entry", () => {
  const more = (source: string) => (path: string) =>
    relative("/", path) === "p/web/reads.ts" ? source : readUnit(path);
  const declared = { ...unitRequest, reads: { "web/reads.ts": ["p/web/fixture.json"] } };
  for (const call of [
    `Bun.resolveSync("./b.json", import.meta.dir)`,
    `require.resolve("./b.json")`,
    `fileURLToPath(import.meta.resolve("./b.json"))`,
  ]) {
    const source = `import { readFileSync } from "node:fs"; readFileSync(${call});`;
    expect(() => groupInputs(declared, "/", more(source))).toThrow(
      "web/reads.ts reads p/web/b.json"
    );
  }
  // A bare specifier of a package outside the workspaces is the install's: no file of the tree.
  const installed = `import { readFileSync } from "node:fs";
    readFileSync(Bun.resolveSync("tailwindcss/theme.css", import.meta.dir));`;
  expect(groupInputs(declared, "/", more(installed))).toContain("p/web/reads.ts");
});

test("a resolve call naming a workspace package is held as a listing of that package", () => {
  const more = (source: string) => (path: string) =>
    relative("/", path) === "p/web/reads.ts" ? source : readUnit(path);
  // lib/src/sub.ts is in the closure already (a.test.ts imports it); lib/data.json is not.
  const files = { "lib/package.json": "x", "lib/src/sub.ts": "x", "lib/data.json": "x" };
  const source = `import { readFileSync } from "node:fs";
    readFileSync(Bun.resolveSync("@w/lib/sub", import.meta.dir));`;
  const declared = { ...unitRequest, files, reads: { "web/reads.ts": ["lib/package.json"] } };
  expect(() => groupInputs(declared, "/", more(source))).toThrow(
    "web/reads.ts lists lib, and its entry names not lib/data.json"
  );
});

test("a file or process function used but as a direct call is refused in a module with an entry", () => {
  const more = (source: string) => (path: string) =>
    relative("/", path) === "p/web/reads.ts" ? source : readUnit(path);
  const declared = { ...unitRequest, reads: { "web/reads.ts": ["p/web/fixture.json"] } };
  for (const source of [
    // An alias of a named import.
    `import { readFileSync } from "node:fs"; const read = readFileSync; read("./b.json");`,
    // A promises chain off the namespace.
    `import * as fs from "node:fs"; await fs.promises.readFile("./b.json");`,
    // A function passed as a value.
    `import { readFileSync } from "node:fs"; ["./b.json"].map(readFileSync);`,
    // A destructured require.
    `const { readFileSync: rf } = require("node:fs"); const read = rf; read("./b.json");`,
    // child_process passed as a value.
    `import { execFileSync } from "node:child_process"; const run = execFileSync; run("cat", ["./b.json"]);`,
    // Bun.file as a value.
    `const open = Bun.file; open("./b.json");`,
  ]) {
    expect(() => groupInputs(declared, "/", more(source))).toThrow("used but as a direct call");
  }
  // A direct call with a resolvable path, `constants`, and a type use pass.
  const direct = `import { readFileSync, constants, type Stats } from "node:fs";
    const flag: number = constants.R_OK; let s: Stats | undefined; readFileSync("web/fixture.json");`;
  expect(groupInputs(declared, "/", more(direct))).toContain("p/web/fixture.json");
  // A destructured require's direct call is a file call with its path checked.
  const required = `const { readFileSync } = require("node:fs"); readFileSync("./hidden.json");`;
  expect(() => groupInputs(declared, "/", more(required))).toThrow(
    "web/reads.ts reads p/hidden.json"
  );
});

test("a module declared outside-only may give a file call a path from its caller, and is still held to each path the walk resolves", () => {
  const more = (source: string) => (path: string) =>
    relative("/", path) === "p/web/reads.ts" ? source : readUnit(path);
  const variable = `import { readFileSync } from "node:fs";
    export const load = (path: string) => readFileSync(path, "utf8");`;
  const outside = { ...unitRequest, reads: { "web/reads.ts": [] }, outside: ["web/reads.ts"] };
  expect(groupInputs(outside, "/", more(variable))).toContain("p/web/reads.ts");
  const alsoTree = `${variable}
    readFileSync(new URL("./fixture.json", import.meta.url));`;
  expect(() => groupInputs(outside, "/", more(alsoTree))).toThrow(
    "web/reads.ts reads p/web/fixture.json"
  );
});

test("a string literal a module gives a file call names a path from the tests' working directory", () => {
  const more = (source: string) => (path: string) =>
    relative("/", path) === "p/web/reads.ts" ? source : readUnit(path);
  // The tests run in the package's directory, p: './hidden.json' is p/hidden.json.
  const hidden = `import { existsSync, readFileSync } from "node:fs"; readFileSync("web/fixture.json");
    if (existsSync("./hidden.json")) readFileSync("./hidden.json");`;
  expect(() => groupInputs(unitRequest, "/", more(hidden))).toThrow(
    "web/reads.ts reads p/hidden.json"
  );
  // A string constant given to a file call names the same path.
  const held = `import { existsSync, readFileSync } from "node:fs"; readFileSync("web/fixture.json");
    const FIXTURE = "./hidden.json"; if (existsSync(FIXTURE)) readFileSync(FIXTURE, "utf8");`;
  expect(() => groupInputs(unitRequest, "/", more(held))).toThrow(
    "web/reads.ts reads p/hidden.json"
  );
  // A path outside the tree is no file of the copy.
  const outside = `import { readFileSync } from "node:fs"; readFileSync("/proc/self/status");`;
  expect(groupInputs(unitRequest, "/", more(outside))).toContain("p/web/reads.ts");
});

test("a unit group refuses a module that imports the file-system module under another name, undeclared", () => {
  // A computed path, so that only the reader check, not the fixed-path one, can refuse it.
  const aliased = `import { readFileSync as rf } from "node:fs"; rf(process.env.FIXTURE ?? "");`;
  const read = (path: string) =>
    relative("/", path) === "p/web/reads.ts" ? aliased : readUnit(path);
  expect(() => groupInputs({ ...unitRequest, readers: [], reads: {} }, "/", read)).toThrow(
    "web/reads.ts"
  );
});
