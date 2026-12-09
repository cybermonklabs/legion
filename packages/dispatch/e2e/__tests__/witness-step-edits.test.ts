import { expect, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { type WitnessStep, witnessCases, witnessControls } from "../witness/cases";
import { expectationOf, judge } from "../witness/judge";
import { emptyRecord } from "../witness/record";
import { recordHeading } from "../witness/report";
import {
  apiEditShown,
  blockIdOf,
  editShown,
  itemReading,
  paragraphReading,
  tableHolding,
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

test("a row deletion needs one fewer row; emptying its cells does not qualify", () => {
  const step = caseStep("T-menu-delete-type");
  const removed = rewrite(table, (node) => {
    if (node.type !== "table") return node;
    const [, first, ...body] = node.content ?? [];
    if (first === undefined) throw new Error("the table has no first body row");
    return {
      ...node,
      content: [
        {
          ...first,
          content: first.content?.map((cell) => ({ ...cell, type: "table_header" })),
          type: "table_header_row",
        },
        ...body,
      ],
    };
  });
  expect(editShown(step, table, removed)).toBeUndefined();
  const emptied = rewrite(table, (node) =>
    node.type === "paragraph" && ["H1", "H2"].includes(textOf(node))
      ? { ...node, content: [] }
      : node
  );
  expect(editShown(step, table, emptied)).toContain("3 rows where 2 were wanted");
  expect(editShown(caseStep("T-drag-empty-type"), table, emptied)).toBeUndefined();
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
    "cut changed the table's cells"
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
