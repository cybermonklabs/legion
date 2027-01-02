import { expect, test } from "bun:test";

import { CHIP_LIMIT, chipWords } from "./node-row-chip";

test("a name that fits is drawn whole, its white space as single spaces", () => {
  expect(chipWords("Add the routes.")).toBe("Add the routes.");
  expect(chipWords("  CORE-12 \n")).toBe("CORE-12");
  expect(chipWords("Store each\n\nnotice in a table.")).toBe("Store each notice in a table.");
  const whole = "a".repeat(CHIP_LIMIT);
  expect(chipWords(whole)).toBe(whole);
});

test("a longer name is its first words, cut at a word, inside the limit with its ellipsis", () => {
  const cut = chipWords("The page draws the whole issue in one reading and nothing is lost.");
  expect(cut).toBe("The page draws the whole issue…");
  expect(cut.length).toBeLessThanOrEqual(CHIP_LIMIT);
  const edge = chipWords("One command, a seeded corpus, a signed-in browser.");
  expect(edge).toBe("One command, a seeded corpus, a…");
  expect(edge.length).toBe(CHIP_LIMIT);
  expect(chipWords("One command, a seeded corpus, as a signed-in browser.")).toBe(
    "One command, a seeded corpus…"
  );
});

test("one unbroken run is cut at the limit, since no word boundary decides it", () => {
  const cut = chipWords("x".repeat(80));
  expect(cut).toBe(`${"x".repeat(CHIP_LIMIT - 1)}…`);
});

test("a short word before a long unbroken run does not stand alone: the run is cut at the limit", () => {
  const moved =
    "数据库迁移完成以后所有的读取都会经过新的索引并且旧的索引会在下一次发布时删除而不会影响任何正在运行的查询也不会改变已经保存的结果";
  for (const limit of [CHIP_LIMIT, 40, 60]) {
    expect(chipWords(`更新 ${moved}`, limit)).toBe(`${`更新 ${moved}`.slice(0, limit - 1)}…`);
  }
  expect(chipWords(`Status ${"😀".repeat(40)}`)).toBe(`Status ${"😀".repeat(12)}…`);
  expect(chipWords("Rename packages/dispatch/web/src/features/conversation-tree/assemble.ts")).toBe(
    "Rename packages/dispatch/web/sr…"
  );
});

test("a target with no words of its own is named by nothing", () => {
  expect(chipWords("")).toBe("");
  expect(chipWords(" \n ")).toBe("");
});

test("an unbroken run cut at the limit never keeps half a character", () => {
  const cut = chipWords(`${"x".repeat(CHIP_LIMIT - 2)}😀${"y".repeat(10)}`);
  expect(cut).toBe(`${"x".repeat(CHIP_LIMIT - 2)}…`);
});
