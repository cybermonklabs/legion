import { expect, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { reportRuns, type WitnessStep, witnessCases, witnessControls } from "../witness/cases";
import { expectationOf, judge } from "../witness/judge";
import { emptyRecord } from "../witness/record";
import { recordHeading } from "../witness/report";
import {
  apiEditShown,
  blockIdOf,
  draggedTableShape,
  editShown,
  itemOrRowReading,
  itemReading,
  listTypeHolding,
  paragraphReading,
  tableHolding,
  textOf,
  withItemAfter,
  withListMarkers,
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

test("the drag's step is Intro in a new cell before B1, B1 unchanged in its own cell, every other row padded", () => {
  expect(editShown(dragStep, table, measuredDrag)).toBeUndefined();
  if (dragStep.edit.kind !== "dragged-to-new-cell") throw new Error("C-drag names no drag");
  expect(draggedTableShape(dragStep.edit, table, measuredDrag)).toEqual({
    shape: {
      cellsPerRow: { after: [3, 3, 3], before: [2, 2, 2] },
      dropped: { column: 0, row: 2, text: "Intro" },
      padded: [
        { column: 2, row: 0, type: "table_header" },
        { column: 2, row: 1, type: "table_cell" },
      ],
      table: 0,
      target: { column: 1, row: 2, text: "B1" },
    },
  });
});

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

test("the drag's table-shape change is no loss, and the judge still counts each word or mark the merge drops", () => {
  const typed = caseStep("C-drag", "B");
  const judged = (tree: DocumentJSON) =>
    judge({
      added: typed.adds,
      deleted: [dragStep.deletes, typed.deletes],
      fixture: expectationOf(table),
      surfaces: [{ name: "merged", tree }],
    });
  const merged = rewrite(measuredDrag, (node) =>
    node.type === "text" && node.text === "B1" ? { ...node, text: "KEPTB1" } : node
  );
  expect(judged(merged).verdict).toBe("no loss");
  expect(judged(measuredDrag).lost.map((loss) => loss.what)).toEqual(["KEPT"]);
  const unmarked = rewrite(merged, (node) =>
    node.type === "text" && node.text === "A1" ? { ...node, marks: [] } : node
  );
  expect(judged(unmarked).lost.map((loss) => loss.what)).toEqual(["strong of A1"]);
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

test("block lookups identify the paragraph, item, table and row the API producer addresses", () => {
  expect(blockIdOf(paragraphReading(list, "ALPHA"), "ALPHA")).toBe("b-000004");
  expect(blockIdOf(itemReading(list, "ALPHA"), "the item")).toBe("b-000003");
  expect(blockIdOf(tableHolding(table, "B1")?.table, "the table")).toBe("b-000002");
  expect(tableHolding(table, "B1")?.row).toBe(2);
  expect(() => blockIdOf(undefined, "absent")).toThrow("absent carries no block id");
});

test("a record's first report line identifies a programmatic producer", () => {
  const entry = witnessCases.find((candidate) => candidate.id === "K-set-markup");
  if (entry === undefined) throw new Error("no K-set-markup case");
  const record = emptyRecord(entry, "a-first", "A first", fixture(entry.seed).markdown);
  expect(recordHeading(record)).not.toContain("programmatic (");
  record.producer.A = {
    does: entry.steps[0].does,
    fallback: false,
    producer: "programmatic-set-node-markup",
    programmatic: true,
  };
  expect(recordHeading(record)).toContain("— programmatic (A: programmatic-set-node-markup)");
});

test("every marker-only write changes just its list markers, keeps boxes, strong text and the released typed word, and retypes back byte for byte", () => {
  for (const seed of [
    "witness-K-bullet",
    "witness-K-strong-run",
    "witness-K-task-checked",
    "witness-K-task-unchecked",
  ]) {
    const markdown = fixture(seed).markdown.replace("KTARGET", "KTARGETKEPT");
    const ordered = withListMarkers(markdown, "KTARGET", "ordered_list");
    expect(ordered, seed).not.toBe(markdown);
    // The markers are the whole difference, not a rewrite of any item's text or checkbox.
    expect(ordered.replace(/^\d+\.\s/gmu, "- "), seed).toBe(markdown);
    expect(withListMarkers(ordered, "KTARGET", "bullet_list"), seed).toBe(markdown);
    expect(ordered, seed).toContain("KTARGETKEPT");
  }
  const bulletMarkdown = fixture("witness-K-bullet").markdown;
  expect(() => withListMarkers(bulletMarkdown, "absent", "ordered_list")).toThrow(
    "no list item line"
  );
});

test("a marker-only write keeps a nested list under its item, and the nested-list retype adds its item after KTARGET", () => {
  const markdown = fixture("witness-K-nested").markdown;
  const ordered = withListMarkers(markdown, "KFIRST", "ordered_list");
  // "1. " is one column wider than "- ", so the nested item moves one column to stay in KFIRST.
  expect(ordered).toBe(
    markdown.replace("- KFIRST\n  - KTARGET\n- KLAST", "1. KFIRST\n   - KTARGET\n2. KLAST")
  );
  expect(withListMarkers(ordered, "KFIRST", "bullet_list")).toBe(markdown);
  expect(withItemAfter(ordered, "KTARGET", "KNESTED")).toBe(
    ordered.replace("   - KTARGET\n", "   - KTARGET\n   - KNESTED\n")
  );
  expect(withItemAfter(ordered, "KFIRST", "KNEW")).toContain("1. KFIRST\n2. KNEW\n");
  expect(() => withItemAfter(markdown, "absent", "KNEW")).toThrow("no list item line");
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

test("each outliner and API move qualifies only with the item beside its named neighbour at the same depth", () => {
  const moved = (order: readonly number[]) =>
    rewrite(bullet, (node) =>
      node.type === "bullet_list"
        ? { ...node, content: order.flatMap((index) => node.content?.[index] ?? []) }
        : node
    );
  for (const [id, writer, order] of [
    ["K-drag", "A", [1, 0, 2]],
    ["K-move-up", "A", [1, 0, 2]],
    ["K-move-down", "A", [0, 2, 1]],
    ["K-api-move", "api", [0, 2, 1]],
  ] as const) {
    const step = caseStep(id, writer);
    expect(editShown(step, bullet, moved(order)), id).toBeUndefined();
    expect(editShown(step, bullet, bullet), id).toContain("where");
    expect(editShown(step, bullet, nested), id).toContain("where");
    // The API's move may read back the page's released typing, but it must still move the item.
    const typed = rewrite(moved(order), (node) =>
      node.type === "text" && node.text === "KTARGET" ? { ...node, text: "KTARGETKEPT" } : node
    );
    expect(apiEditShown(step, bullet, typed), id).toBeUndefined();
  }
  // Main's rewrite in place can put the page's word among an item's words, as `KKEPTLAST`.
  const step = caseStep("K-api-move", "api");
  const inside = retext(moved([0, 2, 1]), "KLAST", "KKEPTLAST");
  expect(apiEditShown(step, bullet, inside)).toBeUndefined();
  expect(apiEditShown(step, bullet, retext(bullet, "KLAST", "KKEPTLAST"))).toContain("where");
});

test("an API move's read-back may hold a page's cut from the item's end or its delete of another item, never the item unmoved", () => {
  const step = caseStep("K-api-move-delete-word", "api");
  const drop = fixture("witness-K-drop").pm_json;
  const order = (indices: readonly number[]) =>
    rewrite(drop, (node) =>
      node.type === "bullet_list"
        ? { ...node, content: indices.flatMap((index) => node.content?.[index] ?? []) }
        : node
    );
  const cut = rewrite(order([0, 2, 1]), (node) =>
    node.type === "text" && node.text === "KTARGET KDROP" ? { ...node, text: "KTARGET" } : node
  );
  expect(apiEditShown(step, drop, cut)).toBeUndefined();
  expect(apiEditShown(step, drop, order([0, 1]))).toBeUndefined();
  expect(apiEditShown(step, drop, order([1, 2]))).toContain("where");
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

test("an API move's read-back may hold a page's word typed after the moved paragraph, never the paragraph unmoved", () => {
  const step = caseStep("K-api-move-paragraph", "api");
  const before = fixture("witness-P-paragraphs").pm_json;
  const typed = retext(before, "PTARGET", "PTARGETKEPT");
  const [first, target, last] = typed.content ?? [];
  if (first === undefined || target === undefined || last === undefined) {
    throw new Error("witness-P-paragraphs holds no three paragraphs");
  }
  expect(apiEditShown(step, before, { ...typed, content: [first, last, target] })).toBeUndefined();
  expect(apiEditShown(step, before, typed)).toContain("where");
});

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

test("the API's move of a whole list qualifies only with that list right after the named one, a page's typing allowed", () => {
  const step = caseStep("K-api-move-list", "api");
  const before = fixture("witness-K-two-lists").pm_json;
  const [intro, first, middle, second] = before.content ?? [];
  if (intro === undefined || first === undefined || middle === undefined || second === undefined) {
    throw new Error("the two-lists seed changed");
  }
  const moved = { ...before, content: [intro, middle, second, first] };
  expect(apiEditShown(step, before, moved)).toBeUndefined();
  expect(apiEditShown(step, before, retext(moved, "AFIRST", "AFIRSTKEPT"))).toBeUndefined();
  expect(apiEditShown(step, before, before)).toContain("does not stand right after");
  expect(apiEditShown(step, before, { ...before, content: [intro, second, first] })).toContain(
    "top-level blocks"
  );
});

test("a page's typing and box check in one step qualify only together", () => {
  const step = caseStep("K-api-move-list", "B");
  const before = fixture("witness-K-two-lists").pm_json;
  const typed = retext(before, "AFIRST", "AFIRSTKEPT");
  const check = (tree: DocumentJSON) =>
    rewrite(tree, (node) =>
      node.type === "list_item" && textOf(node.content?.[0]) === "ASECOND"
        ? { ...node, attrs: { ...node.attrs, checked: true } }
        : node
    );
  expect(editShown(step, before, check(typed))).toBeUndefined();
  expect(editShown(step, before, typed)).toContain("flipped");
  expect(editShown(step, before, check(before))).toContain("KEPT");
});

test("a task toggle qualifies only when that task's checked attribute alone flips", () => {
  const step = caseStep("K-tab-toggle", "B");
  const before = fixture("witness-K-task-unchecked").pm_json;
  const toggle = (tree: DocumentJSON) =>
    rewrite(tree, (node) =>
      node.type === "list_item" && textOf(node.content?.[0]) === "KTARGET"
        ? { ...node, attrs: { ...node.attrs, checked: true } }
        : node
    );
  const checked = toggle(before);
  expect(editShown(step, before, checked)).toBeUndefined();
  expect(editShown(step, before, before)).toContain("box of KTARGET flipped");
  const otherGone = rewrite(checked, (node) =>
    node.type === "list_item" && textOf(node.content?.[0]) === "KLAST" ? null : node
  );
  expect(editShown(step, before, otherGone)).toContain("lost KLAST");
  expect(editShown(step, bullet, bullet)).toContain("is no task");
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

test("a deliberate character delete keeps every block and removes only the named character", () => {
  for (const [name, left] of [
    ["no-report-fresh-inside", "ab"],
    ["fresh-character-at-end", "az"],
  ] as const) {
    const entry = reportRuns.find((run) => run.name === name);
    const step = entry?.case.before?.[0];
    if (entry === undefined || step === undefined) throw new Error(`no ${name} run`);
    const before = fixture(entry.case.seed).pm_json;
    const after = rewrite(before, (node) =>
      node.type === "text" && node.text === "azb" ? { ...node, text: left } : node
    );
    expect(editShown(step, before, after), name).toBeUndefined();
    expect(editShown(step, before, before), name).toBeDefined();
    const other = rewrite(before, (node) =>
      node.type === "text" && node.text === "azb"
        ? { ...node, text: left === "ab" ? "az" : "ab" }
        : node
    );
    expect(editShown(step, before, other), name).toContain(`the tree holds no ${left}`);
    const wrong = rewrite(after, (node) =>
      node.type === "paragraph" && textOf(node) === left ? { ...node, type: "heading" } : node
    );
    expect(editShown(step, before, wrong), name).toContain("changed the tree's blocks");
  }
});

/** `tree`, Intro and a two-item list, with the second item nested in the first, as Tab nests it. */
function nestedSecond(tree: DocumentJSON): DocumentJSON {
  const [intro, outer] = tree.content ?? [];
  const [first, second] = outer?.content ?? [];
  if (intro === undefined || outer === undefined || first === undefined || second === undefined) {
    throw new Error("the tree holds no paragraph and two-item list");
  }
  const nested: DocumentJSON = { content: [second], type: "bullet_list" };
  const deeper: DocumentJSON = { ...first, content: [...(first.content ?? []), nested] };
  return { ...tree, content: [intro, { ...outer, content: [deeper] }] };
}

test("a Tab followed by fresh typing needs both the deeper item and the exact typed text", () => {
  for (const [name, left, typedAt, misplaced] of [
    ["no-report-fresh-inside", "ab", "azb", "abz"],
    ["fresh-character-at-end", "az", "azb", "abz"],
  ] as const) {
    const entry = reportRuns.find((run) => run.name === name);
    const step = entry?.case.steps[0];
    if (entry === undefined || step === undefined) throw new Error(`no ${name} run`);
    const seed = fixture(entry.case.seed).pm_json;
    const retext = (tree: DocumentJSON, from: string, to: string) =>
      rewrite(tree, (node) =>
        node.type === "text" && node.text === from ? { ...node, text: to } : node
      );
    const before = retext(seed, "azb", left);
    const sunk = nestedSecond(before);
    expect(editShown(step, before, retext(sunk, left, typedAt)), name).toBeUndefined();
    expect(editShown(step, before, seed), name).toContain("items above");
    expect(editShown(step, before, sunk), name).toBeDefined();
    expect(editShown(step, before, retext(sunk, left, misplaced)), name).toBeDefined();
  }
});

test("the fallback's one-transaction step needs the q's appended in the item nested under RFIRST", () => {
  const entry = reportRuns.find(({ name }) => name === "alignment-fallback");
  const step = entry?.case.steps.find(({ writer }) => writer === "A");
  if (entry === undefined || step === undefined) throw new Error("no alignment-fallback run");
  expect(step.producers).toEqual(["programmatic-sink-type"]);
  const before = fixture(entry.case.seed).pm_json;
  const items = "a".repeat(999);
  const appended = `${items}${"q".repeat(1_002)}`;
  const appendQs = (node: DocumentJSON) =>
    node.type === "text" && node.text === items ? { ...node, text: appended } : node;
  const nested = nestedSecond(before);
  expect(editShown(step, before, rewrite(nested, appendQs))).toBeUndefined();
  expect(editShown(step, before, nested)).toBeDefined();
  expect(editShown(step, before, rewrite(before, appendQs))).toContain("items above");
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
