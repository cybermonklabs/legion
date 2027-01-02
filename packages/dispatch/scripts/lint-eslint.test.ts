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
  const here = { [`${SOURCES}/inbox/here.ts`]: entry };
  const gone = { [`${SOURCES}/going/gone.ts`]: entry };
  const listed = { ...gone, ...here };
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

  const onDisk = () => JSON.parse(readFileSync(join(root, LIST), "utf8"));

  function write(names: string[], breaches: Record<string, number> = {}) {
    const given: string[] = [];
    const eslint = (files: readonly string[], next = "") => {
      given.push(...files.map((file) => relative(SOURCES, file)));
      expect(onDisk(), "the list while ESLint runs").toEqual(listed);
      const found = Object.entries(breaches).map(([name, count]) => [
        `${SOURCES}/${name}`,
        { refs: { count } },
      ]);
      const kept = JSON.parse(readFileSync(next, "utf8"));
      writeFileSync(next, JSON.stringify({ ...kept, ...Object.fromEntries(found) }));
      return 0;
    };
    const error = spyOn(console, "error").mockImplementation(() => {});
    const log = spyOn(console, "log").mockImplementation(() => {});
    try {
      const args = ["--write", ...names.map((name) => join(root, SOURCES, name))];
      const status = main(args, root, eslint);
      const said = [...error.mock.calls, ...log.mock.calls].flat().join("\n");
      return { status, given, said, list: onDisk() };
    } finally {
      error.mockRestore();
      log.mockRestore();
    }
  }

  test("a folder or a pattern is each file in it", () => {
    for (const named of ["going", "going/**/*.{ts,tsx}"]) {
      expect({ named, ...write([named]) }).toMatchObject({
        named,
        status: 0,
        given: ["going/a.ts", "going/deep/b.tsx"],
        list: here,
      });
      writeFileSync(join(root, LIST), JSON.stringify(listed));
    }
  });

  test("a name that is neither on disk nor in the list is refused, and the list stays", () => {
    const { said, ...result } = write(["going/a.ts", "inbxo"]);
    expect(result).toEqual({ status: 1, given: [], list: listed });
    expect(said).toContain(`${SOURCES}/inbxo`);
  });

  test("a deleted file loses its entries, and ESLint does not get it", () => {
    const { said, ...result } = write(["going/gone.ts"]);
    expect(result).toEqual({ status: 0, given: [], list: here });
    expect(said).toContain("gone.ts does not exist, so the list names it no more");
  });

  test("a renamed file beside another needs both its names", () => {
    const { said, ...refused } = write(["inbox/here.ts"]);
    expect(refused).toEqual({ status: 1, given: [], list: listed });
    expect(said).toContain("going/gone.ts is in the list and does not exist.");
    expect(
      write(["inbox/here.ts", "going/a.ts", "going/gone.ts"], { "going/a.ts": 1 })
    ).toMatchObject({ status: 0, list: { [`${SOURCES}/going/a.ts`]: entry } });
  });

  test("a new breach is refused, and the list stays and is not said to change", () => {
    const { said, ...result } = write(["going"], { "going/a.ts": 2 });
    expect(result).toEqual({ status: 1, given: ["going/a.ts", "going/deep/b.tsx"], list: listed });
    expect(said).toContain("refs: 2 -> 3");
    expect(said).not.toContain("names it no more");
  });
});
