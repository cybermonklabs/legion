import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { grownRules, shareOf, writeSuppressions } from "../web/scripts/lint-eslint";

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

test("--write for a deleted file takes its entries out, and ESLint gets only files that exist", () => {
  const dir = mkdtempSync(join(tmpdir(), "lint-eslint-"));
  try {
    const path = join(dir, "list.json");
    const kept = { "here.ts": { refs: { count: 1 } } };
    const given: string[][] = [];
    const eslint = (files: readonly string[]) => {
      given.push([...files]);
      return files.includes("gone.ts") ? 2 : 0;
    };
    for (const named of [["gone.ts"], ["gone.ts", "clean.ts"]]) {
      writeFileSync(path, JSON.stringify({ ...kept, "gone.ts": { refs: { count: 2 } } }));
      expect(writeSuppressions(named, ["clean.ts", "here.ts"], path, eslint)).toBe(0);
      expect(JSON.parse(readFileSync(path, "utf8"))).toEqual(kept);
    }
    expect(given).toEqual([["clean.ts"]]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
