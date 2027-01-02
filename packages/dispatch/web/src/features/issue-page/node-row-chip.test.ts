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

test("however long the words before a long unbroken run are, the run keeps its place up to the limit", () => {
  const runs = [
    "packages/dispatch/web/src/features/conversation-tree/views/assemble-and-render-conversation",
    "数据库迁移完成以后所有的读取都会经过新的索引并且旧的索引会在下一次发布时删除而不会影响任何正在运行的查询也不会改变已经保存的结果",
    "a".repeat(90),
  ];
  for (const limit of [CHIP_LIMIT, 40, 60, 80]) {
    for (let before = 1; before < limit - 2; before += 1) {
      for (const run of runs) {
        const line = `${"w".repeat(before)} ${run.repeat(2)}`;
        const cut = chipWords(line, limit);
        expect(line.startsWith(cut.slice(0, -1))).toBe(true);
        expect(cut.length).toBeGreaterThanOrEqual(limit - 1);
      }
    }
  }
});

test("a word that crosses the limit goes whole, and no more than that word is lost", () => {
  expect(chipWords("The team reviews internationalization today", 32)).toBe("The team reviews…");
  expect(chipWords("Deployment of the service is complete now, for all", 40)).toBe(
    "Deployment of the service is complete…"
  );
});

test("what tells two long names apart stays, whatever the length of the run that crosses the limit", () => {
  for (const [east, west] of [
    ["prod/us-east/rollout", "prod/us-west/rollout"],
    ["prod/us-east/rollouts", "prod/us-west/rollouts"],
    ["/productionreadiness", "/acceptancereadiness"],
    ["数据库迁移完成以后所有的读取都会经过新的", "索引在下一次发布时删除而不影响任何查询也不"],
    ["データベースの移行が完了した後の読み取りは", "古い索引は次のリリースで削除されるため影響"],
    ["us-east-rollout", "us-west-rollout"],
    ["9a8b7c6d5e4f3a2b", "9a8b7c1d5e4f3a2b"],
    ["treeRowStore", "treeRowWidth"],
  ] as const) {
    const names = [east, west].map((end) => `Deployment checklist ${end} of today`);
    const cut = names.map((name) => chipWords(name));
    expect(cut[0]).not.toBe(cut[1] as string);
    for (const [at, words] of cut.entries()) {
      expect(words).toBe(`${names[at]?.slice(0, CHIP_LIMIT - 1)}…`);
    }
  }
});

test("a mark that no sentence puts around a word keeps the run in its place up to the limit", () => {
  for (const mark of "/\\\\@#$%&*+=_-~|<>^`") {
    for (const end of [`${mark}productionreadiness`, `productionreadiness${mark}`]) {
      const name = `Deployment checklist ${end} of today`;
      expect(chipWords(name), end).toBe(`${name.slice(0, CHIP_LIMIT - 1)}…`);
    }
  }
  for (const mark of ".,:;!?") {
    const name = `Deployment checklist ${mark}productionreadiness of today`;
    expect(chipWords(name), mark).toBe(`${name.slice(0, CHIP_LIMIT - 1)}…`);
  }
  for (const end of [
    "productionreadiness.",
    "productionreadiness,",
    "“productionready”",
    "(productionready)",
  ]) {
    expect(chipWords(`Deployment checklist ${end} of today`), end).toBe("Deployment checklist…");
  }
});

test("only a plain word goes whole at the limit, and never one of more than 20 letters", () => {
  const before = "Deployment checklist of";
  for (const word of [
    "internationalization",
    "(internationalising)",
    "INTERNATIONAL",
    "مسؤوليات",
  ]) {
    expect(chipWords(`${before} ${word} and more`)).toBe(
      `${before} ${word} and more`.length > CHIP_LIMIT &&
        `${before} ${word}`.length > CHIP_LIMIT - 1
        ? `${before}…`
        : `${before} ${word}…`
    );
  }
  expect(chipWords(`${before} internationalizations`)).toBe("Deployment checklist of interna…");
});

test("a target with no words of its own is named by nothing", () => {
  expect(chipWords("")).toBe("");
  expect(chipWords(" \n ")).toBe("");
});

test("an unbroken run cut at the limit never keeps half a character", () => {
  const cut = chipWords(`${"x".repeat(CHIP_LIMIT - 2)}😀${"y".repeat(10)}`);
  expect(cut).toBe(`${"x".repeat(CHIP_LIMIT - 2)}…`);
});
