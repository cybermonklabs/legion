/** Every browser row takes its `test` from e2e/online.ts, directly or through e2e/test.ts or
 *  e2e/stub/stub-test.ts, so that each page is held to the online state its row declares and the
 *  check that a page started in that state runs. A module that took Playwright's own `test` would
 *  declare rows, or extend a `test`, outside that fixture, and its pages would take their online
 *  state from the machine again. So a value import of `test` from `@playwright/test` is refused
 *  in every module of e2e/ but two: online.ts itself, and measure.ts, which the Playwright config
 *  and the measure reporter load in the runner and which calls `test.step` and `test.info` alone. */
import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";

const e2e = fileURLToPath(new URL("..", import.meta.url));
const allowed = new Set(["online.ts", "measure.ts"]);

/** The specifiers of each value import of `@playwright/test` in `source` that bind its `test`. */
function playwrightTestImports(source: string): string[] {
  const found: string[] = [];
  for (const match of source.matchAll(
    /import\s+(type\s+)?\{([^}]*)\}\s*from\s*"@playwright\/test"/gu
  )) {
    if (match[1] !== undefined) continue;
    for (const specifier of (match[2] ?? "").split(",")) {
      const name = specifier.trim();
      if (/^test(\s+as\s+\w+)?$/u.test(name)) found.push(name);
    }
  }
  return found;
}

/** Every TypeScript module of e2e/ but the Bun tests and their fixtures, relative to e2e/. */
function modules(directory: string): string[] {
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const path = join(directory, entry.name);
    if (entry.isDirectory()) return entry.name === "__tests__" ? [] : modules(path);
    return entry.name.endsWith(".ts") ? [relative(e2e, path)] : [];
  });
}

test("the check names a value import of Playwright's test, and passes a type import or another name", () => {
  expect(playwrightTestImports('import { expect, test } from "@playwright/test";')).toEqual([
    "test",
  ]);
  expect(
    playwrightTestImports('import {\n  type Page,\n  test as base,\n} from "@playwright/test";')
  ).toEqual(["test as base"]);
  expect(playwrightTestImports('import type { test } from "@playwright/test";')).toEqual([]);
  expect(
    playwrightTestImports('import { expect, type TestInfo } from "@playwright/test";')
  ).toEqual([]);
  expect(playwrightTestImports('import { expect, test } from "./online";')).toEqual([]);
});

test("no module of e2e/ but online.ts and measure.ts takes Playwright's own test", () => {
  const listed = modules(e2e);
  // The walk saw the suite: a check over no module would pass with nothing read.
  expect(listed).toContain("online.ts");
  expect(listed).toContain("shell.stub.e2e.ts");
  expect(listed.length).toBeGreaterThan(200);
  const taking = listed
    .filter((path) => !allowed.has(path))
    .filter((path) => playwrightTestImports(readFileSync(join(e2e, path), "utf8")).length > 0);
  expect(
    taking,
    "import test from e2e/online.ts (or e2e/test.ts, e2e/stub/stub-test.ts) instead"
  ).toEqual([]);
});
