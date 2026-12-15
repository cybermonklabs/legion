import { expect, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { type MissingBlock, missingBlocks, placeOf, surfaceBlocks } from "../witness/blocks";
import { textOf } from "../witness/step-edits";

/** Rewrites a tree's nodes without changing the shared fixture objects; null removes a node. */
function rewrite(
  tree: DocumentJSON,
  change: (node: DocumentJSON) => DocumentJSON | null
): DocumentJSON {
  const children = (tree.content ?? []).flatMap((child) => {
    const changed = change(child);
    return changed === null ? [] : [rewrite(changed, change)];
  });
  return tree.content === undefined ? tree : { ...tree, content: children };
}

function named(missing: readonly MissingBlock[]) {
  return missing.map(({ at, block, deleted, heldIn, words }) => ({
    at,
    block,
    deleted,
    heldIn,
    words: words.join(" "),
  }));
}

const siblings = fixture("witness-L-plain-rule-siblings").pm_json;
const table = fixture("witness-T-header-delete-type").pm_json;
const bullet = fixture("witness-K-bullet").pm_json;

const ruleKept = rewrite(siblings, (node) =>
  node.type === "paragraph" && ["ALPHA", "BRAVO"].includes(textOf(node)) ? null : node
);
const itemGone = rewrite(siblings, (node) =>
  node.type === "list_item" && textOf(node).includes("ALPHA") ? null : node
);

// The plain rule item beside siblings: both writers delete its paragraphs on purpose. The merged
// tree keeps the item holding its rule; storage drops the item and the rule with it, which holds
// no word, so the item is no step's deletion.
test("a surface that lost an item and its rule names both, apart from the paragraphs deleted on purpose", () => {
  const deleted = ["ALPHA", "BRAVO"];
  expect(missingBlocks(siblings, siblings, deleted)).toEqual([]);
  expect(named(missingBlocks(siblings, ruleKept, deleted))).toEqual([
    { at: "1.1.0", block: "paragraph", deleted: true, heldIn: undefined, words: "ALPHA" },
    { at: "1.1.1", block: "paragraph", deleted: true, heldIn: undefined, words: "BRAVO" },
  ]);
  expect(named(missingBlocks(siblings, itemGone, deleted))).toEqual([
    { at: "1.1", block: "list_item", deleted: false, heldIn: undefined, words: "ALPHA BRAVO" },
    { at: "1.1.0", block: "paragraph", deleted: true, heldIn: undefined, words: "ALPHA" },
    { at: "1.1.1", block: "paragraph", deleted: true, heldIn: undefined, words: "BRAVO" },
    { at: "1.1.2", block: "hr", deleted: false, heldIn: undefined, words: "" },
  ]);
});

// The header row deleted and the first body row promoted, with KEPT typed into A1: the body row
// and its cells are gone as blocks of their type, and their words stand in the header row.
test("a promoted body row is gone as a row and names the header row that holds its words", () => {
  const promoted = rewrite(table, (node) => {
    if (node.type === "text" && node.text === "A1") return { ...node, text: "KEPTA1" };
    if (node.type !== "table") return node;
    const [, first, ...body] = node.content ?? [];
    if (first === undefined) throw new Error("the table has no first body row");
    const header = {
      ...first,
      content: first.content?.map((cell) => ({ ...cell, type: "table_header" })),
      type: "table_header_row",
    };
    return { ...node, content: [header, ...body] };
  });
  const header = { at: "1.0", block: "table_header_row" };
  expect(named(missingBlocks(table, promoted, ["H1", "H2"]))).toEqual([
    { at: "1.0", block: "table_header_row", deleted: true, heldIn: undefined, words: "H1 H2" },
    { at: "1.0.0", block: "table_header", deleted: true, heldIn: undefined, words: "H1" },
    { at: "1.0.0.0", block: "paragraph", deleted: true, heldIn: undefined, words: "H1" },
    { at: "1.0.1", block: "table_header", deleted: true, heldIn: undefined, words: "H2" },
    { at: "1.0.1.0", block: "paragraph", deleted: true, heldIn: undefined, words: "H2" },
    { at: "1.1", block: "table_row", deleted: false, heldIn: header, words: "A1 A2" },
    {
      at: "1.1.0",
      block: "table_cell",
      deleted: false,
      heldIn: { at: "1.0.0", block: "table_header" },
      words: "A1",
    },
    {
      at: "1.1.1",
      block: "table_cell",
      deleted: false,
      heldIn: { at: "1.0.1", block: "table_header" },
      words: "A2",
    },
  ]);
});

// A Tab sinks KTARGET into a list of KFIRST's item: the item moved, so no block is gone.
test("a block that moved under another parent is held where it went", () => {
  const sunk = rewrite(bullet, (node) => {
    if (node.type !== "bullet_list" || node.content?.length !== 3) return node;
    const [first, target, last] = node.content;
    if (first === undefined || target === undefined || last === undefined) return node;
    const nested = { ...node, content: [target] };
    return { ...node, content: [{ ...first, content: [...(first.content ?? []), nested] }, last] };
  });
  expect(missingBlocks(bullet, sunk, [])).toEqual([]);
  const gone = rewrite(bullet, (node) =>
    node.type === "list_item" && textOf(node) === "KTARGET" ? null : node
  );
  expect(named(missingBlocks(bullet, gone, [])).map(({ at, block }) => [at, block])).toEqual([
    ["1.1", "list_item"],
    ["1.1.0", "paragraph"],
  ]);
});

test("a surface that answered no tree is named with its refusal", () => {
  expect(surfaceBlocks({ name: "live:a", process: "a", refused: "500" }, table, [])).toEqual({
    missing: [],
    process: "a",
    refused: "500",
    surface: "live:a",
  });
});

test("an inserted word's place names its block, the blocks above it and the block before it", () => {
  const paragraph = { content: [{ text: "INSERTED", type: "text" }], type: "paragraph" };
  const after = { ...table, content: [...(table.content ?? []), paragraph] };
  expect(placeOf(after, "INSERTED")).toEqual({
    after: { at: "1", block: "table" },
    at: "2",
    block: "paragraph",
    within: [],
    word: "INSERTED",
  });
  const inCell = rewrite(table, (node) =>
    node.type === "text" && node.text === "B1" ? { ...node, text: "B1 INSERTED" } : node
  );
  expect(placeOf(inCell, "INSERTED")).toEqual({
    after: null,
    at: "1.2.0.0",
    block: "paragraph",
    within: ["table", "table_row", "table_cell"],
    word: "INSERTED",
  });
  expect(placeOf(table, "INSERTED").at).toBeNull();
});
