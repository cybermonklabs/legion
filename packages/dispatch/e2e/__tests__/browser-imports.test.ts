import { expect, test } from "bun:test";
import { existsSync, readFileSync, statSync } from "node:fs";
import { fileURLToPath } from "node:url";
import {
  bundler,
  dependencies,
  listenerRoots,
  moduleClosure,
  programOptions,
  renderManifest,
  resolveModule,
  stubRoot,
} from "../browser-imports";

const readDisk = (path: string) =>
  existsSync(path) && statSync(path).isFile() ? readFileSync(path, "utf8") : undefined;

// Each specifier as TypeScript's Bundler resolution reads it: `./middle.js` names middle.ts,
// `./lazy.mjs` names lazy.mts, and `./dir` its index.
const sources: Record<string, string> = {
  "/e2e/row.e2e.ts": `import './side'; export { x } from './middle.js';
    const a = import('./lazy.mjs'); const b = require('./dir');`,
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

/** tsconfig.base.json's mapping of the harness's package name, rooted at / for these sources. */
const aliased = () => ({
  ...bundler,
  baseUrl: "/",
  paths: { "@legion/dispatch-e2e/*": ["e2e/*"] },
});

test("the harness's package name resolves through the program's paths, and fails closed without them", () => {
  const readAlias = (path: string) =>
    path === "/e2e/alias.e2e.ts" ? `import { s } from '@legion/dispatch-e2e/side';` : read(path);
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
      ? `import { test } from 'bun:test'; import { api } from '@legion/contracts';`
      : undefined;
  expect(moduleClosure(["/e2e/packages.e2e.ts"], readPackages)).toEqual(["/e2e/packages.e2e.ts"]);
});

test("the package's programs are its tsconfig.json's references, the e2e one taking the rest", () => {
  const packageDir = fileURLToPath(new URL("../..", import.meta.url)).replace(/\/$/u, "");
  const optionsOf = programOptions(packageDir);
  const spec = `${packageDir}/e2e/settings.e2e.ts`;
  expect(optionsOf(spec).paths).toEqual({ "@legion/dispatch-e2e/*": ["./e2e/*"] });
  expect(resolveModule("@legion/dispatch-e2e/api", spec, readDisk, optionsOf(spec))).toBe(
    `${packageDir}/e2e/api.ts`
  );
  expect(optionsOf(`${packageDir}/no/such/module.ts`)).toBe(optionsOf(spec));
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

// The render resolves every import through TypeScript (e2e/browser-imports.ts): 6.4 s on a dev
// box and 6.8 s in a build-cluster pod, past Bun's 5 s default for a test. The bound is the budget
// rule's (.github/ci-notes/dispatch-browser.md): that maximum plus 15 per cent, rounded up to the
// next whole minute.
test("the checked-in browser import manifest matches the source graph", () => {
  const e2e = fileURLToPath(new URL("..", import.meta.url));
  const checkedIn = readFileSync(`${e2e}/browser-imports.bzl`, "utf8");
  expect(
    checkedIn === renderManifest(e2e),
    "packages/dispatch/e2e/browser-imports.bzl is not the import graph of this tree: a spec was " +
      "added, removed or renamed, or a harness or web module's imports changed. Write it again " +
      "from the repository root with `bun packages/dispatch/e2e/browser-imports.ts` and commit it."
  ).toBe(true);
}, 60_000);
