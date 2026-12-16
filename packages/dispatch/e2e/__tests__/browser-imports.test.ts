import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import {
  dependencies,
  listenerRoots,
  moduleClosure,
  renderManifest,
  resolveModule,
  stubRoot,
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

/** The manifest row's own limit, in milliseconds. Its work runs in this process and starts no
 *  child: `renderManifest` parses every module of the browser suite's import graph, about 1 050
 *  files and 20 MB, with the TypeScript compiler, about 5 s of CPU on an idle dev box. The rule of
 *  `bounded-subprocess.ts` holds it: at least three times the largest reading of its kind, here the
 *  row's own time in the whole lane. The readings: 15.9 s and 16.2 s at main 88530c67, and 12.7 s
 *  and 32.4 s with the render that reads each file once, each from the JUnit report of `bun test
 *  --parallel=8 --timeout 60000 e2e/__tests__` in a cgroup of 4 CPUs beside ten busy loops, on a
 *  dev box on 2026-12-16; and 60.95 s at main on CI's test-arm64 leg (run 49836644360, job
 *  153562758984), the largest, where bun failed the row against the lane's 60 s limit. That is
 *  the time the row ended, not when the limit fired: the row runs to its end in one turn of the
 *  event loop, so bun's timer is read only after it, and bun reports the row's own time. Three
 *  times 60.95 s is 182.85 s, rounded up to 183 s. A later run may read more: the limit holds
 *  while it stays at least three times the largest reading. */
const manifestRowLimit = 183_000;

test(
  "the checked-in browser import manifest matches the source graph",
  () => {
    const e2e = fileURLToPath(new URL("..", import.meta.url));
    const checkedIn = readFileSync(`${e2e}/browser-imports.bzl`, "utf8");
    expect(
      checkedIn === renderManifest(e2e),
      "packages/dispatch/e2e/browser-imports.bzl is not the import graph of this tree: a spec was " +
        "added, removed or renamed, or a harness or web module's imports changed. Write it again " +
        "from the repository root with `bun packages/dispatch/e2e/browser-imports.ts` and commit it."
    ).toBe(true);
  },
  manifestRowLimit
);
