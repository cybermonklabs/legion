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
      ? `import { test } from 'bun:test'; import { api } from '@legion/contracts';`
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
