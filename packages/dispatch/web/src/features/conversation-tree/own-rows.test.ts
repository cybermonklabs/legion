import { expect, test } from "bun:test";

import { assembleTree } from "./assemble";
import { linesWithOwnRows, sentAmong } from "./own-rows";
import { rowIdOf } from "./row-id";
import { answered, IDS, nodeId, READER, treeNode } from "./tree-fixtures";
import { drawnItems, type Line, type LineKind, type LineWords } from "./tree-lines";

const WORDS = "Same order as the log.";
const OLD = nodeId(1);
const NEW = nodeId(2);
const BOB = { id: "bob", kind: "user" as const };

const post = treeNode({ author: [READER], id: IDS.post, kind: "comment", text: "A log." });
const ask = answered(treeNode({ id: IDS.q1, kind: "ask", text: "Which order?" }, post), {
  selected: ["Write order"],
});
const POST = rowIdOf("comment", IDS.post);
const ANSWER = `${rowIdOf("ask", IDS.q1)}/answer`;

const row = (id: string, more: Partial<Parameters<typeof treeNode>[0]> = {}, under = post) =>
  treeNode({ author: [READER], id, kind: "comment", text: WORDS, ...more }, under);

type Nodes = Parameters<typeof assembleTree>[0];

function sentLine(
  key: string,
  {
    at = [],
    kind = "post",
    lines = [],
    now = {},
    parent = POST,
    words = { text: WORDS },
  }: {
    readonly at?: Nodes;
    readonly kind?: LineKind;
    readonly lines?: readonly Line[];
    readonly now?: Partial<LineWords>;
    readonly parent?: string;
    readonly words?: LineWords;
  } = {}
): Line {
  const tree = assembleTree([post, ask, ...at]);
  return {
    after: null,
    create: {
      ...words,
      among: sentAmong(parent, words, tree, lines),
      key,
      request: { body: {}, method: "POST", path: "/" },
    },
    key: `line:${key}`,
    kind,
    parent,
    ...words,
    ...now,
  };
}

function wordsDrawn(lines: readonly Line[], arrived: Nodes): readonly string[] {
  const tree = assembleTree([post, ask, ...arrived]);
  const own = new Map(lines.map((line) => [line.key, line.text]));
  return drawnItems(tree, linesWithOwnRows(lines, tree, READER.id), new Set())
    .filter(({ id }) => (own.get(id) ?? tree.rows.get(id)?.text) === WORDS)
    .map(({ id }) => id);
}

test("a sent line whose row the tree brings before the answer stands once, also under an answer", () => {
  expect(wordsDrawn([sentLine("a")], [row(NEW)])).toEqual(["line:a"]);
  expect(
    wordsDrawn(
      [sentLine("a", { parent: ANSWER })],
      [row(NEW, { made_at: "2030-01-01T00:00:00Z" }, ask)]
    )
  ).toEqual(["line:a"]);
});

test("a row that is not the sent line's own stays in sight: one that stood there before, another person's, one of another kind and one in another place", () => {
  const OLD_ROW = rowIdOf("comment", OLD);
  const NEW_ROW = rowIdOf("comment", NEW);
  expect(wordsDrawn([sentLine("a", { at: [row(OLD)] })], [row(OLD)])).toContain(OLD_ROW);
  expect(wordsDrawn([sentLine("a", { at: [row(OLD)] })], [row(OLD), row(NEW)])).toEqual([
    "line:a",
    OLD_ROW,
  ]);
  expect(wordsDrawn([sentLine("a")], [row(NEW, { author: [BOB] })])).toContain(NEW_ROW);
  expect(wordsDrawn([sentLine("a", { kind: "question" })], [row(NEW)])).toContain(NEW_ROW);
  expect(wordsDrawn([sentLine("a", { parent: ANSWER })], [row(NEW)])).toContain(NEW_ROW);
});

test("a stored row stays in sight when its line can no longer be sent: an emptied post, a post cut down to a kind, and a check without its claim or its fails-when", () => {
  const NEW_ROW = rowIdOf("comment", NEW);
  const drawn = (line: Line, arrived: Nodes) =>
    drawnItems(
      assembleTree([post, ask, ...arrived]),
      linesWithOwnRows([line], assembleTree([post, ask, ...arrived]), READER.id),
      new Set()
    ).map(({ id }) => id);
  expect(drawn(sentLine("a", { now: { text: "Other words." } }), [row(NEW)])).not.toContain(
    NEW_ROW
  );
  expect(drawn(sentLine("a", { now: { text: " " } }), [row(NEW)])).toContain(NEW_ROW);
  expect(drawn(sentLine("a", { now: { text: "#check" } }), [row(NEW)])).toContain(NEW_ROW);

  const words = { negative: "A reader waits.", text: WORDS };
  const stored = row(NEW, { attributes: { negative_control: words.negative }, kind: "check" });
  const CHECK_ROW = rowIdOf("check", NEW);
  const check = (now: Partial<LineWords>) => sentLine("a", { kind: "check", now, words });
  expect(drawn(check({}), [stored])).not.toContain(CHECK_ROW);
  expect(drawn(check({ text: "" }), [stored])).toContain(CHECK_ROW);
  expect(drawn(check({ negative: "" }), [stored])).toContain(CHECK_ROW);
});

test("two lines with the same words each stand for one row of their own", () => {
  const both = [sentLine("a"), sentLine("b")];
  expect(wordsDrawn(both, [row(NEW)])).toHaveLength(2);
  expect(wordsDrawn(both, [row(OLD), row(NEW)])).toHaveLength(2);
  const first: Line = { ...sentLine("a"), stored: { id: OLD, kind: "comment" } };
  const next = sentLine("b", { lines: [first] });
  expect(wordsDrawn([next], [row(OLD)]), "the first one's row after it was answered").toEqual([
    "line:b",
    rowIdOf("comment", OLD),
  ]);
});
