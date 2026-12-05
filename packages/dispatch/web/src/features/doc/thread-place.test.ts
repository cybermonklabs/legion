import { expect, test } from "bun:test";
import type { CurrentTextTree } from "@legion/contracts";
import older from "../refs/__fixtures__/display-trees.json";
import corpus from "./__fixtures__/text-reads.json";
import { placeThread } from "./thread-place";

test.each([
  ["D1", corpus.a, 0, "paragraph"],
  ["D1", corpus.a, 1, "paragraph"],
  ["D2", corpus.b, 0, "paragraph"],
  ["D7", corpus.g, 2, "paragraph"],
  ["D14", corpus.m, 0, "code_block"],
] as const)("%s: direct placement needs only the served block ID", (_id, row, i, type) => {
  const anchor = row.anchors[i];
  const tree: CurrentTextTree = row.markdown_tree;
  expect(tree.content?.find((block) => block.type === type)?.attrs?.blockId).toBe(anchor.block_id);
  expect(placeThread(tree, anchor.block_id, undefined)).toEqual({
    kind: "placed",
    id: anchor.block_id,
  });
});

test.each([
  ["D3", corpus.c, 0, "table"],
  ["D4", corpus.d, 0, "bullet_list"],
  ["D4", corpus.d, 1, "blockquote"],
  ["D13", corpus.l, 0, "callout"],
  ["D15", corpus.n, 0, "ask"],
] as const)(
  "%s: the live path resolves a nested anchor by its first ID, not its index",
  (_id, row, i, type) => {
    const anchor = row.anchors[i];
    const tree: CurrentTextTree = row.markdown_tree;
    const top = tree.content?.filter((block) => block.type === type).at(-1)?.attrs?.blockId;
    if (top === undefined) throw new Error(`The served ${type} carries no block ID`);
    expect(placeThread(tree, anchor.block_id, undefined)).toEqual({ kind: "pending" });
    const path = { path: anchor.block_path.path.map((entry) => ({ ...entry, index: 900 })) };
    expect(placeThread(tree, anchor.block_id, path)).toEqual({ kind: "placed", id: top });
  }
);

test("D6: an unreadable ask supplies no drawn ID, and neither adjacent paragraph loses its ID", () => {
  const { anchors, markdown_tree: tree } = corpus.f;
  const [before, after, inside] = anchors;
  for (const anchor of [before, after]) {
    expect(placeThread(tree, anchor.block_id, undefined)).toEqual({
      kind: "placed",
      id: anchor.block_id,
    });
  }
  expect(placeThread(tree, inside.block_id, inside.block_path)).toEqual({ kind: "unplaced" });
});

test("D8: an older tree can place a typed block through its own ID, not a plain paragraph", () => {
  const ask = older.find(({ name }) => name === "an-answered-decision");
  const paragraph = older.find(({ name }) => name === "one-paragraph");
  if (ask === undefined || paragraph === undefined) throw new Error("Missing old text captures");
  expect(placeThread(paragraph.latest, "p", { path: [{ id: "p" }] })).toEqual({ kind: "unplaced" });
  expect(placeThread(ask.latest, "body", { path: [{ id: "q2" }] })).toEqual({
    kind: "placed",
    id: "q2",
  });
});

test("D9: a missing or stale block path cannot place an anchor", () => {
  const row = corpus.c;
  const anchor = row.anchors[0];
  expect(placeThread(row.markdown_tree, anchor.block_id, undefined)).toEqual({ kind: "pending" });
  expect(placeThread(row.markdown_tree, anchor.block_id, null)).toEqual({ kind: "unplaced" });
  expect(placeThread(row.markdown_tree, anchor.block_id, { path: [{ id: "absent" }] })).toEqual({
    kind: "unplaced",
  });
});
