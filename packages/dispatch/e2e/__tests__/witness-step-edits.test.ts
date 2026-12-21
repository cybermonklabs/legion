import { expect, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { reportRuns, type WitnessStep, witnessCases, witnessControls } from "../witness/cases";
import { expectationOf, judge } from "../witness/judge";
import {
  apiEditShown,
  editShown,
  itemOrRowReading,
  listTypeHolding,
  textOf,
} from "../witness/step-edits";

function caseStep(id: string, writer = "A"): WitnessStep {
  const entry = [...witnessCases, ...witnessControls].find((candidate) => candidate.id === id);
  const step = entry?.steps.find((candidate) => candidate.writer === writer);
  if (step === undefined) throw new Error(`no step ${id} ${writer}`);
  return step;
}

/** Rewrites fixture nodes without changing the shared fixture objects; null removes a node. */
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

const list = fixture("witness-L-checked-heading-only").pm_json;
const table = fixture("witness-T-header-delete-type").pm_json;
const bullet = fixture("witness-K-bullet").pm_json;
const nested = fixture("witness-K-nested").pm_json;

const removeAlpha = rewrite(list, (node) =>
  node.type === "paragraph" && textOf(node) === "ALPHA" ? null : node
);

// A vanished word alone is not a paragraph deletion. An empty paragraph or a lifted block is
// an unexercised producer, not the step that the concurrent paragraph-delete case measures.
test("paragraph deletion qualifies only when the paragraph element alone is gone", () => {
  const step = caseStep("L-checked-heading-only");
  expect(editShown(step, list, removeAlpha)).toBeUndefined();
  const emptied = rewrite(list, (node) =>
    node.type === "paragraph" && textOf(node) === "ALPHA" ? { ...node, content: [] } : node
  );
  expect(editShown(step, list, emptied)).toContain("not the one before less the paragraph");
  expect(editShown(step, list, list)).toContain("still holds ALPHA");
  const lostMark = rewrite(removeAlpha, (node) =>
    node.type === "text" && node.text === "DELTA" ? { ...node, marks: [] } : node
  );
  expect(editShown(step, list, lostMark)).toContain("not the one before less the paragraph");
});

test("API paragraph deletion allows a released peer deletion but still needs its own element gone", () => {
  const step = caseStep("A-checked-delete-p2", "api");
  const peer = caseStep("A-checked-delete-p2", "B");
  const removedBoth = rewrite(removeAlpha, (node) =>
    node.type === "paragraph" && textOf(node) === "BRAVO" ? null : node
  );
  expect(apiEditShown(step, list, removedBoth)).toBeUndefined();
  expect(editShown(step, list, removedBoth)).toContain("lost BRAVO");
  expect(apiEditShown(step, list, list)).toContain("still holds ALPHA");
  const emptied = rewrite(list, (node) =>
    node.type === "paragraph" && textOf(node) === "ALPHA" ? { ...node, content: [] } : node
  );
  expect(apiEditShown(step, list, emptied)).toContain("still has its element");
  const lostOther = rewrite(removedBoth, (node) =>
    node.type === "text" && node.text?.includes("CHARLIE") ? null : node
  );
  expect(apiEditShown(step, list, lostOther)).toBeUndefined();
  const judgement = judge({
    added: [],
    deleted: [step.deletes, peer.deletes],
    fixture: expectationOf(list),
    surfaces: [{ name: "API read-back", tree: lostOther }],
  });
  expect(judgement.lost.map((loss) => loss.what)).toContain("CHARLIE");
});

test("API paragraph deletion checks its target despite a peer typing in another paragraph", () => {
  const step = caseStep("A-checked-type-p2", "api");
  const after = rewrite(removeAlpha, (node) =>
    node.type === "text" && node.text === "BRAVO" ? { ...node, text: "BRAVOKEPT" } : node
  );
  expect(apiEditShown(step, list, after)).toBeUndefined();
  const keptTarget = rewrite(list, (node) =>
    node.type === "text" && node.text === "BRAVO" ? { ...node, text: "BRAVOKEPT" } : node
  );
  expect(apiEditShown(step, list, keptTarget)).toContain("still holds ALPHA");
});

/** `table` with its header row gone and, where `promoted`, its first body row made the header. */
function withoutHeader(promoted: boolean): DocumentJSON {
  return rewrite(table, (node) => {
    if (node.type !== "table") return node;
    const [, first, ...body] = node.content ?? [];
    if (first === undefined) throw new Error("the table has no first body row");
    const header = {
      ...first,
      content: first.content?.map((cell) => ({ ...cell, type: "table_header" })),
      type: "table_header_row",
    };
    return { ...node, content: [promoted ? header : first, ...body] };
  });
}

test("a row deletion needs one fewer row; emptying its cells does not qualify", () => {
  const step = caseStep("T-menu-delete-type");
  const removed = withoutHeader(true);
  expect(editShown(step, table, removed)).toBeUndefined();
  const emptied = rewrite(table, (node) =>
    node.type === "paragraph" && ["H1", "H2"].includes(textOf(node))
      ? { ...node, content: [] }
      : node
  );
  expect(editShown(step, table, emptied)).toContain("3 rows where 2 were wanted");
  expect(editShown(caseStep("T-drag-empty-type"), table, emptied)).toBeUndefined();
});

test("a header row left to repair qualifies only once the first body row is the header", () => {
  const step = caseStep("T-repair-promote-type");
  expect(editShown(step, table, withoutHeader(true))).toBeUndefined();
  expect(editShown(step, table, withoutHeader(false))).toContain(
    "first row is a table_row, so no repair promoted a body row"
  );
  const emptied = rewrite(table, (node) =>
    node.type === "paragraph" && ["H1", "H2"].includes(textOf(node))
      ? { ...node, content: [] }
      : node
  );
  expect(editShown(step, table, emptied)).toContain("3 rows where 2 were wanted");
});

test("typing qualifies in its target block, not another block holding the added word", () => {
  const step = caseStep("A-checked-type-p2", "B");
  const typed = rewrite(list, (node) =>
    node.type === "text" && node.text === "BRAVO" ? { ...node, text: "BRAVOKEPT" } : node
  );
  expect(editShown(step, list, typed)).toBeUndefined();
  const elsewhere = rewrite(list, (node) =>
    node.type === "text" && node.text === "Intro" ? { ...node, text: "IntroKEPT" } : node
  );
  expect(editShown(step, list, elsewhere)).toContain("where Intro ALPHA BRAVOKEPT");
  expect(editShown(step, list, list)).toContain("holds no KEPT");
});

test("a cut removes its words but keeps the table's cells, including empty paragraphs", () => {
  const cut = rewrite(table, (node) =>
    node.type === "paragraph" && ["B1", "B2"].includes(textOf(node))
      ? { ...node, content: [] }
      : node
  );
  expect(editShown(caseStep("C-cut-selection"), table, cut)).toBeUndefined();
  const removedCell = rewrite(cut, (node) =>
    node.type === "table_cell" && textOf(node) === "" ? null : node
  );
  expect(editShown(caseStep("C-cut-selection"), table, removedCell)).toContain(
    "cut changed the tree's blocks"
  );
});

test("a cell split is two paragraphs in the original cell, not a paragraph after the table", () => {
  const split = rewrite(table, (node) =>
    node.type === "table_cell" && textOf(node) === "B1"
      ? { ...node, content: [...(node.content ?? []), { type: "paragraph" }] }
      : node
  );
  const outside: DocumentJSON = {
    ...table,
    content: [...(table.content ?? []), { type: "paragraph" }],
  };
  expect(editShown(caseStep("C-programmatic"), table, split)).toBeUndefined();
  expect(editShown(caseStep("C-programmatic"), table, outside)).toContain("holds paragraph");
  expect(editShown(caseStep("C-enter"), table, outside)).toBeUndefined();
  expect(editShown(caseStep("C-enter"), table, table)).toContain("changed nothing");
});

// The drag of Intro onto B1 as Chromium's drop leaves the writer's own tree: Intro's paragraph
// kept and empty, a new cell holding Intro immediately before B1's cell, B1's paragraph in the
// next cell, and one empty cell appended to the header row and to the first body row. The new
// cell carries the block id B1's cell had; B1's paragraph keeps its own in a cell of a new id.
const dragStep = caseStep("C-drag");
const [intro, grid] = table.content ?? [];
const [[h1, h2], [a1, a2], [b1, b2]] = (grid.content ?? []).map((row) => [...(row.content ?? [])]);
const b1Paragraph = b1.content?.[0] ?? { type: "paragraph" };

/** A cell of `type` with block id `id`, holding one paragraph of `runs`. */
function cellOf(type: string, id: string, runs: readonly DocumentJSON[] = []): DocumentJSON {
  return {
    attrs: { blockId: id },
    content: [{ attrs: { blockId: `${id}-p` }, content: runs, type: "paragraph" }],
    type,
  };
}

/** The table seed's document with `source` for Intro's paragraph and the table's rows `rows`. */
function dragTree(source: DocumentJSON, rows: readonly (readonly DocumentJSON[])[]): DocumentJSON {
  const templates = grid.content ?? [];
  return {
    ...table,
    content: [
      source,
      { ...grid, content: rows.map((cells, index) => ({ ...templates[index], content: cells })) },
    ],
  };
}

const emptied: DocumentJSON = { ...intro, content: [] };
const introCell: DocumentJSON = {
  ...cellOf("table_cell", "intro", intro.content),
  attrs: b1.attrs,
};
const b1Moved: DocumentJSON = { ...b1, attrs: { ...b1.attrs, blockId: "b1-moved" } };
const padH = cellOf("table_header", "pad-h");
const padA = cellOf("table_cell", "pad-a");
const measuredDrag = dragTree(emptied, [
  [h1, h2, padH],
  [a1, a2, padA],
  [introCell, b1Moved, b2],
]);

test("the drag refuses Intro in B1's cell, a two-paragraph cell, the new cell elsewhere, a short row and a changed B1", () => {
  const refused = "the tree is not the one before with Intro moved to a new cell before B1";
  const b1Holding = (runs: readonly DocumentJSON[]) => ({
    ...b1,
    content: [{ ...b1Paragraph, content: runs }],
  });
  const wrong: Readonly<Record<string, DocumentJSON>> = {
    "Intro inside B1's cell": dragTree(emptied, [
      [h1, h2],
      [a1, a2],
      [b1Holding([...(intro.content ?? []), ...(b1Paragraph.content ?? [])]), b2],
    ]),
    "B1's cell holding two paragraphs": dragTree(emptied, [
      [h1, h2],
      [a1, a2],
      [{ ...b1, content: [{ content: intro.content, type: "paragraph" }, b1Paragraph] }, b2],
    ]),
    "the new cell after B1": dragTree(emptied, [
      [h1, h2, padH],
      [a1, a2, padA],
      [b1Moved, introCell, b2],
    ]),
    "the new cell in another row": dragTree(emptied, [
      [h1, h2, padH],
      [introCell, a1, a2],
      [b1, b2, cellOf("table_cell", "pad-b")],
    ]),
    "no other row padded": dragTree(emptied, [
      [h1, h2],
      [a1, a2],
      [introCell, b1Moved, b2],
    ]),
    "a pad before the header cells": dragTree(emptied, [
      [padH, h1, h2],
      [a1, a2, padA],
      [introCell, b1Moved, b2],
    ]),
    "a pad holding text": dragTree(emptied, [
      [h1, h2, cellOf("table_header", "pad-h", [{ text: "PAD", type: "text" }])],
      [a1, a2, padA],
      [introCell, b1Moved, b2],
    ]),
    "B1 bold": dragTree(emptied, [
      [h1, h2, padH],
      [a1, a2, padA],
      [introCell, b1Holding([{ marks: [{ type: "strong" }], text: "B1", type: "text" }]), b2],
    ]),
    "Intro's paragraph removed": { ...measuredDrag, content: measuredDrag.content?.slice(1) },
    "Intro also left in its paragraph": dragTree(intro, [
      [h1, h2, padH],
      [a1, a2, padA],
      [introCell, b1Moved, b2],
    ]),
  };
  for (const [shape, after] of Object.entries(wrong)) {
    const why = editShown(dragStep, table, after) ?? "qualified";
    const reason = why.startsWith(refused) ? refused : why;
    expect({ reason, shape }).toEqual({ reason: refused, shape });
  }
  const copied = dragTree(emptied, [
    [h1, h2, padH],
    [a1, a2, padA],
    [introCell, { ...b1Moved, content: [{ ...b1Paragraph, attrs: { blockId: "b1-copy" } }] }, b2],
  ]);
  expect(editShown(dragStep, table, copied)).toContain("with another block id");
});

test("Tab and Shift-Tab qualify only when the target item's nesting moves one level", () => {
  expect(editShown(caseStep("K-tab"), bullet, nested)).toBeUndefined();
  expect(editShown(caseStep("K-shift-tab"), nested, bullet)).toBeUndefined();
  expect(editShown(caseStep("K-tab"), bullet, bullet)).toContain("where 1 were wanted");
  expect(editShown(caseStep("K-shift-tab"), nested, nested)).toContain("where 0 were wanted");
  expect(
    editShown(caseStep("K-set-markup"), bullet, fixture("witness-K-ordered").pm_json)
  ).toBeUndefined();
  expect(editShown(caseStep("K-set-markup"), bullet, bullet)).toContain("not a ordered_list");
});

test("whole-table deletion refuses an empty table whose words alone are gone", () => {
  const step = caseStep("control:T-menu-delete-type:delete-table");
  const gone: DocumentJSON = { ...table, content: table.content?.slice(0, 1) };
  const empty = rewrite(table, (node) => (node.type === "table" ? { ...node, content: [] } : node));
  expect(editShown(step, table, gone)).toBeUndefined();
  expect(editShown(step, table, empty)).toBe("the whole table was not removed");
});

test("a retype and retype back shows its final type, while each write is checked against the type that it names", () => {
  const step = caseStep("K-markdown-markers", "api");
  const ordered = fixture("witness-K-ordered").pm_json;
  expect(apiEditShown(step, bullet, bullet)).toBeUndefined();
  expect(apiEditShown(step, bullet, ordered)).toContain("not a bullet_list");
  expect(listTypeHolding(ordered, "KTARGET")).toBe("ordered_list");
  expect(listTypeHolding(bullet, "KTARGET")).toBe("bullet_list");
  expect(listTypeHolding(bullet, "absent")).toBeUndefined();
});

test("the API's move of a top-level paragraph qualifies only with the paragraph after the named block", () => {
  const step = caseStep("control:K-tab:api-move-paragraph", "api");
  const [intro, list] = bullet.content ?? [];
  if (intro === undefined || list === undefined) throw new Error("the bullet seed changed");
  expect(apiEditShown(step, bullet, { ...bullet, content: [list, intro] })).toBeUndefined();
  expect(apiEditShown(step, bullet, bullet)).toContain("where");
});

/** `tree` with each text node reading `from` reading `to`. */
function retext(tree: DocumentJSON, from: string, to: string): DocumentJSON {
  return rewrite(tree, (node) =>
    node.type === "text" && node.text === from ? { ...node, text: to } : node
  );
}

test("the API's typed word qualifies beside a page's Tab of its item, never at another word", () => {
  const step = caseStep("K-tab-api-word", "api");
  const before = fixture("witness-K-drop").pm_json;
  const typed = retext(before, "KTARGET KDROP", "KTARGET KDROPKAPI");
  const tabbed = (tree: DocumentJSON): DocumentJSON => {
    const [intro, outer] = tree.content ?? [];
    const [first, target, last] = outer?.content ?? [];
    if (intro === undefined || outer === undefined) throw new Error("the drop seed changed");
    if (first === undefined || target === undefined || last === undefined) {
      throw new Error("the drop seed's list holds no three items");
    }
    const sunk = { ...first, content: [...(first.content ?? []), { ...outer, content: [target] }] };
    return { ...tree, content: [intro, { ...outer, content: [sunk, last] }] };
  };
  expect(apiEditShown(step, before, typed)).toBeUndefined();
  expect(apiEditShown(step, before, tabbed(typed))).toBeUndefined();
  expect(apiEditShown(step, before, tabbed(before))).toContain("holds no KAPI");
  const elsewhere = retext(before, "KTARGET KDROP", "KTARGETKAPI KDROP");
  expect(apiEditShown(step, before, elsewhere)).toContain("where");
});

test("one Undo removes the carried text in its own block, not the same word in another block, and Redo restores it once", () => {
  const entry = witnessCases.find(({ id }) => id === "K-tab-redo");
  const [undo, redo] = entry?.after ?? [];
  if (undo === undefined || redo === undefined) throw new Error("no typist Undo and Redo");
  const typed = rewrite(nested, (node) =>
    node.type === "text" && node.text === "KTARGET" ? { ...node, text: "KTARGETKEPT" } : node
  );
  expect(editShown(undo, typed, nested)).toBeUndefined();
  expect(editShown(undo, typed, typed)).toContain("still holds KEPT");
  const elsewhere = rewrite(nested, (node) =>
    node.type === "text" && node.text === "Intro" ? { ...node, text: "IntroKEPT" } : node
  );
  expect(editShown(undo, elsewhere, nested)).toContain("no KTARGETKEPT");
  expect(editShown(redo, nested, typed)).toBeUndefined();
  expect(editShown(redo, nested, nested)).toContain("holds no KEPT");
});

test("an Undo of an item delete qualifies only when the absent item is back once; a Milkdown list-order retype needs the changed list", () => {
  const entry = witnessCases.find(({ id }) => id === "K-undo-delete-tab");
  const restore = entry?.before?.[1];
  if (restore === undefined) throw new Error("no Undo of the item delete");
  const removed = rewrite(bullet, (node) =>
    node.type === "list_item" && textOf(node.content?.[0]) === "KTARGET" ? null : node
  );
  expect(editShown(restore, removed, bullet)).toBeUndefined();
  expect(editShown(restore, removed, removed)).toContain("holds no KTARGET");
  expect(editShown(restore, bullet, bullet)).toContain("already holds");
  const twice = rewrite(bullet, (node) =>
    node.type === "bullet_list"
      ? { ...node, content: [...(node.content ?? []), ...(node.content?.slice(1, 2) ?? [])] }
      : node
  );
  expect(editShown(restore, removed, twice)).toContain("2 items reading KTARGET");
  const listOrder = caseStep("K-list-order");
  expect(editShown(listOrder, bullet, fixture("witness-K-ordered").pm_json)).toBeUndefined();
  expect(editShown(listOrder, bullet, bullet)).toContain("not a ordered_list");
});

test("saving a node changes no tree, and a saved paste restores exactly that node after its anchor", () => {
  for (const name of ["paste-list-item", "paste-row"]) {
    const entry = reportRuns.find((run) => run.name === name);
    const save = entry?.case.before?.[0];
    const paste = entry?.case.steps[0];
    if (entry === undefined || save === undefined || paste === undefined) {
      throw new Error(`no ${name} run`);
    }
    const full = fixture(entry.case.seed).pm_json;
    const text = entry.report?.element ?? "";
    const removed = rewrite(full, (node) => (itemOrRowReading(node, text) ? null : node));
    expect(editShown(save, full, full), name).toBeUndefined();
    expect(editShown(save, full, removed), name).toBeDefined();
    expect(editShown(paste, removed, full), name).toBeUndefined();
    expect(editShown(paste, full, full), name).toBeDefined();
  }
});
