import { afterEach, beforeEach, describe, expect, spyOn, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";

import { grownRules, main, shareOf } from "../web/scripts/lint-eslint";

test("the shares hold each file once, those of one TypeScript program together", () => {
  const [app, build, tests, reviews] = [
    ["app.tsx", "features/doc/ProofDocument.tsx", "lib/paths.ts"],
    ["asset-sizes-in-build.ts"],
    ["__tests__/setup.ts", "app.test.tsx", "features/doc/doc-fixture.ts"],
    ["features/agents/agents.review.ts", "route-redirect.review.ts"],
  ].map((names) => names.map((name) => `packages/dispatch/web/src/${name}`));
  const ordered = [app, build, tests, reviews].flatMap((names) => names ?? []);
  const files = [...ordered].sort();
  for (let total = 1; total <= 9; total += 1) {
    const shares = Array.from({ length: total }, (_, index) => shareOf(files, index, total));
    expect(shares.flat(), `${total} shares`).toEqual(ordered);
  }
});

test("a rule with more breaches than the list held is named, and a moved file is not", () => {
  const before = { "old.ts": { refs: { count: 2 }, purity: { count: 1 } } };
  expect(grownRules(before, { "new.ts": { refs: { count: 2 } } })).toEqual([]);
  expect(grownRules(before, { ...before, "new.ts": { refs: { count: 1 } } })).toEqual([
    "refs: 2 -> 3",
  ]);
});

describe("--write", () => {
  const SOURCES = "packages/dispatch/web/src";
  const LIST = "packages/dispatch/eslint-suppressions.json";
  const entry = { refs: { count: 1 } };
  const listed = { [`${SOURCES}/going/gone.ts`]: entry, [`${SOURCES}/inbox/here.ts`]: entry };
  let root = "";

  beforeEach(() => {
    root = mkdtempSync(join(tmpdir(), "lint-eslint-"));
    for (const name of ["going/a.ts", "going/deep/b.tsx", "inbox/here.ts"]) {
      mkdirSync(dirname(join(root, SOURCES, name)), { recursive: true });
      writeFileSync(join(root, SOURCES, name), "");
    }
    writeFileSync(join(root, LIST), JSON.stringify(listed));
  });
  afterEach(() => rmSync(root, { recursive: true, force: true }));

  function write(...names: string[]) {
    const given: string[] = [];
    const eslint = (files: readonly string[]) => {
      given.push(...files.map((file) => relative(SOURCES, file)));
      return 0;
    };
    const status = main(
      ["--write", ...names.map((name) => join(root, SOURCES, name))],
      root,
      eslint
    );
    return { status, given, list: JSON.parse(readFileSync(join(root, LIST), "utf8")) };
  }

  test("a folder or a pattern is each file in it", () => {
    for (const named of ["going", "going/**/*.{ts,tsx}"]) {
      const { status, given } = write(named);
      expect({ named, status, given }).toEqual({
        named,
        status: 0,
        given: ["going/a.ts", "going/deep/b.tsx"],
      });
    }
  });

  test("a name that is neither on disk nor in the list is refused, and the list stays", () => {
    const error = spyOn(console, "error").mockImplementation(() => {});
    try {
      expect(write("going/a.ts", "inbxo")).toEqual({ status: 1, given: [], list: listed });
      expect(error.mock.calls.join()).toContain(`${SOURCES}/inbxo`);
    } finally {
      error.mockRestore();
    }
  });

  test("a deleted file loses its entries, and ESLint does not get it", () => {
    const list = { [`${SOURCES}/inbox/here.ts`]: entry };
    expect(write("going/gone.ts")).toEqual({ status: 0, given: [], list });
  });
});
