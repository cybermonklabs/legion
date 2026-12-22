import { expect, test } from "bun:test";
import { existsSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import {
  bundler,
  type ClosureRequest,
  dependencies,
  groupInputs,
  moduleClosure,
  programOptions,
  resolveModule,
} from "../browser-imports";

const readDisk = (path: string) =>
  existsSync(path) && statSync(path).isFile() ? readFileSync(path, "utf8") : undefined;

/** tsconfig.base.json's mapping of the harness's package name, rooted at /. */
const aliased = () => ({
  ...bundler,
  baseUrl: "/",
  paths: { "@legion/dispatch-e2e/*": ["e2e/*"] },
});

test("the harness's package name resolves through the program's paths, and fails closed without them", () => {
  const readAlias = (path: string) => {
    if (path === "/e2e/alias.e2e.ts") return `import { s } from '@legion/dispatch-e2e/side';`;
    if (path === "/e2e/side.ts") return "export const s = 1;";
    return undefined;
  };
  expect(moduleClosure(["/e2e/alias.e2e.ts"], readAlias, new Map(), aliased)).toEqual([
    "/e2e/alias.e2e.ts",
    "/e2e/side.ts",
  ]);
  expect(() => moduleClosure(["/e2e/alias.e2e.ts"], readAlias)).toThrow(
    "TypeScript resolves no module for @legion/dispatch-e2e/side"
  );
});

test("a workspace package or a runtime module is left to its own label", () => {
  const readPackages = (path: string) =>
    path === "/e2e/packages.e2e.ts"
      ? `import { test } from 'bun:test'; import { api } from '@legion/contracts/dispatch-tools';`
      : undefined;
  expect(moduleClosure(["/e2e/packages.e2e.ts"], readPackages)).toEqual(["/e2e/packages.e2e.ts"]);
});

test("a JavaScript module resolves to itself, not to the declaration file beside it", () => {
  const files: Record<string, string> = {
    "/e2e/typed.e2e.ts": `import { x } from './lib.js'; import { y } from './cjs.cjs';`,
    "/e2e/lib.js": "export const x = 1;",
    "/e2e/lib.d.ts": "export declare const x: number;",
    "/e2e/cjs.cjs": "module.exports = { y: 1 };",
    "/e2e/cjs.d.cts": "export declare const y: number;",
  };
  expect(moduleClosure(["/e2e/typed.e2e.ts"], (path) => files[path])).toEqual([
    "/e2e/cjs.cjs",
    "/e2e/lib.js",
    "/e2e/typed.e2e.ts",
  ]);
});

test("a program whose extends target is undeclared fails, naming it", () => {
  const files: Record<string, string> = {
    "/p/e2e/tsconfig.json": JSON.stringify({ extends: "../tsconfig.base.json" }),
  };
  expect(() => programOptions("/p/e2e", (path) => files[path])).toThrow("tsconfig.base.json");
  files["/p/tsconfig.base.json"] = JSON.stringify({
    compilerOptions: { module: "ESNext", moduleResolution: "Bundler" },
  });
  expect(programOptions("/p/e2e", (path) => files[path])("/p/e2e/a.ts").moduleResolution).toBe(
    bundler.moduleResolution
  );
});

test("each module takes the options of its program: e2e/tsconfig.json or a program it references", () => {
  const e2e = fileURLToPath(new URL("..", import.meta.url)).replace(/\/$/u, "");
  const optionsOf = programOptions(e2e, readDisk);
  const spec = `${e2e}/settings.e2e.ts`;
  expect(optionsOf(spec).paths).toEqual({ "@legion/dispatch-e2e/*": ["./e2e/*"] });
  expect(resolveModule("@legion/dispatch-e2e/api", spec, readDisk, optionsOf(spec))).toBe(
    `${e2e}/api.ts`
  );
  const app = optionsOf(join(e2e, "../web/src/main.tsx"));
  expect(app).not.toBe(optionsOf(spec));
  expect(app.configFilePath).toBe(join(e2e, "../web/tsconfig.app.json"));
  expect(optionsOf(join(e2e, "../no/such/module.ts"))).toBe(optionsOf(spec));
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

test("a unit closure keeps an explicitly exported stylesheet", () => {
  const withStyles: Record<string, string> = {
    ...unit,
    "p/web/a.test.ts": `import "@w/lib/style.css";`,
    "lib/package.json": JSON.stringify({ exports: { "./style.css": "./src/lib.css" } }),
    "lib/src/lib.css": '@import "./nested.css";',
    "lib/src/nested.css": "a { color: red; }",
  };
  const request = { ...unitRequest, reads: { "../lib/src/lib.css": ["lib/src/nested.css"] } };
  expect(groupInputs(request, "/", (path) => withStyles[relative("/", path)])).toEqual([
    "lib/package.json",
    "lib/src/lib.css",
    "lib/src/nested.css",
    "p/web/a.test.ts",
    "p/web/preload.ts",
  ]);
});

test("a unit closure keeps an extensionless ESM import's runtime file", () => {
  const esm: Record<string, string> = {
    ...unit,
    "lib/src/sub.ts": `export { s } from "./runtime";`,
    "lib/src/runtime.d.ts": "export declare const s: number;",
    "lib/src/runtime.mjs": "export const s = 1;",
  };
  expect(groupInputs(unitRequest, "/", (path) => esm[relative("/", path)])).toContain(
    "lib/src/runtime.mjs"
  );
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
