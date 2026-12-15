import { expect, test } from "bun:test";
import type { DocumentJSON, DocumentMarkJSON } from "@legion/proof-editor/document-json";

import { fixture, pmdocFixtures } from "../../web/src/__tests__/pmdoc-fixtures";
import { type OrderId, witnessCases, witnessControls } from "../witness/cases";
import {
  type CellContentRule,
  type Deletion,
  expectationOf,
  expected,
  judge,
  judgeNotProducible,
  NOTHING,
  netChange,
  type SurfaceRead,
} from "../witness/judge";
import { type PlacementExpectation, placementOf } from "../witness/placement";
import { docOf, treeOf } from "../witness/shadow";

// The witness's loss judge (e2e/witness/judge.ts), one row for each line of the plan's "The
// judge's table", over trees of the corpus's witness seeds changed as a surface would show them.
// The fixture each row judges against is the seed's own reading (`expectationOf`), and the stored
// surface is the seed's Yjs update read as the witness reads storage (`shadow.treeOf`). The row
// of the measured duplicate builds the header the planning probe measured, `**A**` + `**A1**`,
// whose text is `AA1`: `A1` is kept there and the `A` is a duplicated fragment, which the judge
// reads as no loss and the placement of two header deletes refuses. The placement rows
// (e2e/witness/placement.ts) read the trees a run of a structural case can leave against the
// placement the case table names for it: the right one, and one for each misplacement a person
// would see. The last row holds `shadow.treeOf` to every fixture of the corpus: it writes
// y-prosemirror's `yDocToProsemirrorJSON` over the `Y` Node can load, so the fixture table's own
// trees are what it must read back.

const list = fixture("witness-L-checked-bullet-list-only");
const emptied = fixture("witness-L-checked-none-only");
const table = fixture("witness-T-header-delete-type");
const kBullet = fixture("witness-K-bullet");
const kNested = fixture("witness-K-nested");

/** `tree` with each node replaced by what `change` answers for it, its children changed first: no
 *  node drops it, one node or more stand in its place. */
function rewrite(tree: DocumentJSON, change: (node: DocumentJSON) => DocumentJSON[]): DocumentJSON {
  const walk = (node: DocumentJSON): DocumentJSON[] => {
    const content = node.content?.flatMap(walk);
    return change(content === undefined ? node : { ...node, content });
  };
  const [root] = walk(tree);
  if (root === undefined) throw new Error("the rewrite dropped the document");
  return root;
}

/** The text of a node's own text children. */
function textOf(node: DocumentJSON): string {
  return (node.content ?? []).map((child) => child.text ?? "").join("");
}

/** The stored surface of a fixture: its Yjs update, read as the witness reads storage. */
function storedTree(entry: { readonly yjs_update_v1_b64: string }): DocumentJSON {
  return treeOf(docOf([new Uint8Array(Buffer.from(entry.yjs_update_v1_b64, "base64"))]));
}

/** The losses of a judgement, without their sentences. */
function losses(
  surfaces: readonly SurfaceRead[],
  deleted: readonly Deletion[] = [],
  added: readonly string[] = []
) {
  const judgement = judge({ added, deleted, fixture: expectationOf(list.pm_json), surfaces });
  return judgement.lost.map(({ kind, process, surface, what }) => ({
    kind,
    surface,
    what,
    ...(process === undefined ? {} : { process }),
  }));
}

const deleting = (words: readonly string[]): Deletion => ({ ...NOTHING, words });

const strong: DocumentMarkJSON = { attrs: { marker: "*" }, type: "strong" };

/** The table seed after its header row's delete: the first body row promoted into the header,
 *  each of its cells' paragraphs with `prefix` before its text, and the second body row after it,
 *  as the planning probe measured a header delete (`prefix` none) and two of them (a strong `A`,
 *  each writer's promoted copy of the row beside the other's). */
function promotedTable(prefix: readonly DocumentJSON[]): DocumentJSON {
  const [intro, tableNode] = table.pm_json.content ?? [];
  const [header, firstRow, secondRow] = tableNode?.content ?? [];
  if (intro === undefined || tableNode === undefined || header === undefined) {
    throw new Error("the table seed holds no Intro, table and header row");
  }
  if (firstRow === undefined || secondRow === undefined) {
    throw new Error("the table seed holds no two body rows");
  }
  const promoted: DocumentJSON = {
    ...header,
    content: (firstRow.content ?? []).map((cell, index) => ({
      ...(header.content?.[index] ?? cell),
      content: (cell.content ?? []).map((paragraph) => ({
        ...paragraph,
        content: [...prefix, ...(paragraph.content ?? [])],
      })),
    })),
  };
  return { ...table.pm_json, content: [intro, { ...tableNode, content: [promoted, secondRow] }] };
}

/** The placement the case table names for the case or control `id` in `order`. */
function placementFor(id: string, order: OrderId): PlacementExpectation {
  const entry = [...witnessCases, ...witnessControls].find((candidate) => candidate.id === id);
  const placement = entry?.placement?.[order];
  if (placement === undefined) {
    throw new Error(`the case table names no placement for ${id} ${order}`);
  }
  return placement;
}

/** The kinds of the placement failures `tree` holds against `placement`, in the order named. */
function failureKinds(tree: DocumentJSON, placement: PlacementExpectation): string[] {
  return placementOf(tree, placement).map(({ kind }) => kind);
}

/** `tree` with `runs` at the `edge` of the text of each paragraph that reads `text`, as a typist's
 *  keystrokes there leave it. */
function typedAt(
  tree: DocumentJSON,
  text: string,
  edge: "before" | "after",
  runs: readonly DocumentJSON[]
): DocumentJSON {
  return rewrite(tree, (node) => {
    if (node.type !== "paragraph" || textOf(node) !== text) return [node];
    const content = node.content ?? [];
    const typed = edge === "before" ? [...runs, ...content] : [...content, ...runs];
    return [{ ...node, content: typed }];
  });
}

const keptRun: DocumentJSON = { text: "KEPT", type: "text" };
const strongKept: DocumentJSON = { marks: [strong], text: "KEPT", type: "text" };

/** The header row's delete with KEPT typed at the start of `**A1**`, carried into the promoted
 *  header as the cell's own strong text: what T-menu-delete-type and T-api-delete-row must
 *  leave. */
const promotedWithKept = typedAt(promotedTable([]), "A1", "before", [strongKept]);

/** KEPT typed at the end of KTARGET, nested under KFIRST as a Tab leaves it, and in the flat list
 *  as the seed holds it. */
const nestedTyped = typedAt(kNested.pm_json, "KTARGET", "after", [keptRun]);
const flatTyped = typedAt(kBullet.pm_json, "KTARGET", "after", [keptRun]);

test("every word, mark and box state on every surface, none deleted: no loss", () => {
  const judgement = judge({
    added: [],
    deleted: [],
    fixture: expectationOf(list.pm_json),
    surfaces: [
      { name: "stored", tree: storedTree(list) },
      { name: "reloaded:A", tree: list.pm_json },
      { name: "live:a", process: "a", tree: list.pm_json },
      { name: "reader:b", process: "b", tree: list.pm_json },
    ],
  });
  expect(judgement.expected).toEqual({
    boxes: [{ checked: true, words: ["ALPHA", "BRAVO", "CHARLIE", "DELTA"] }],
    marks: [{ mark: "strong", word: "DELTA" }],
    words: ["Intro", "ALPHA", "BRAVO", "CHARLIE", "DELTA"],
  });
  expect(judgement).toMatchObject({ duplicated: [], extra: [], lost: [], verdict: "no loss" });
});

test("CHARLIE missing from the stored tree, none deleted: a loss of CHARLIE, stored", () => {
  const stored = rewrite(storedTree(list), (node) => (node.text === "CHARLIE " ? [] : [node]));
  expect(
    losses([
      { name: "stored", tree: stored },
      { name: "reloaded:A", tree: list.pm_json },
    ])
  ).toEqual([{ kind: "word", surface: "stored", what: "CHARLIE" }]);
});

test("DELTA without its strong mark on a reloaded page, none deleted: a loss of the mark of DELTA, reloaded", () => {
  const unmarked = rewrite(list.pm_json, (node) =>
    node.text === "DELTA" ? [{ text: "DELTA", type: "text" }] : [node]
  );
  expect(
    losses([
      { name: "stored", tree: list.pm_json },
      { name: "reloaded:A", tree: unmarked },
    ])
  ).toEqual([{ kind: "mark", surface: "reloaded:A", what: "strong of DELTA" }]);
});

test("a checked item read unchecked or plain on a surface, none deleted: a loss of the box state, on that surface", () => {
  const reading = (checked: boolean | null) =>
    rewrite(list.pm_json, (node) =>
      node.type === "list_item" && node.attrs?.checked === true
        ? [{ ...node, attrs: { ...node.attrs, checked } }]
        : [node]
    );
  const what = "checked=true of the item holding ALPHA BRAVO CHARLIE DELTA";
  expect(
    losses([
      { name: "stored", tree: list.pm_json },
      { name: "live:a", process: "a", tree: reading(false) },
      { name: "reader:a", process: "a", tree: reading(null) },
    ])
  ).toEqual([
    { kind: "box", process: "a", surface: "live:a", what },
    { kind: "box", process: "a", surface: "reader:a", what },
  ]);
});

test("an item both writers emptied of their paragraphs gone with its box, ALPHA by A and BRAVO by B: a loss of the box state, which no writer deleted", () => {
  const gone = rewrite(emptied.pm_json, (node) => (node.type === "bullet_list" ? [] : [node]));
  const judgement = judge({
    added: [],
    deleted: [deleting(["ALPHA"]), deleting(["BRAVO"])],
    fixture: expectationOf(emptied.pm_json),
    surfaces: [{ name: "stored", tree: gone }],
  });
  expect(judgement.verdict).toBe("loss");
  expect(judgement.lost.map(({ kind, surface, what }) => ({ kind, surface, what }))).toEqual([
    { kind: "box", surface: "stored", what: "checked=true of the item holding no word left" },
  ]);
});

test("ALPHA missing, ALPHA deleted by A: no loss", () => {
  const without = rewrite(list.pm_json, (node) =>
    node.type === "paragraph" && textOf(node) === "ALPHA" ? [] : [node]
  );
  expect(losses([{ name: "stored", tree: without }], [deleting(["ALPHA"])])).toEqual([]);
});

test("every word of the item missing, the whole item deleted: no loss", () => {
  const gone = rewrite(list.pm_json, (node) =>
    node.type === "bullet_list" && node.content?.some((child) => child.attrs?.checked === true)
      ? []
      : [node]
  );
  const whole: Deletion = {
    boxes: [{ checked: true, words: ["ALPHA", "BRAVO", "CHARLIE", "DELTA"] }],
    marks: [{ mark: "strong", word: "DELTA" }],
    words: ["ALPHA", "BRAVO", "CHARLIE", "DELTA"],
  };
  expect(expectationOf(gone).words).toEqual(["Intro"]);
  expect(losses([{ name: "stored", tree: gone }], [whole])).toEqual([]);
});

test("two more empty paragraphs, every word kept, none deleted: no loss", () => {
  const empty: DocumentJSON = { type: "paragraph" };
  const padded = rewrite(list.pm_json, (node) =>
    node.type === "doc" ? [{ ...node, content: [...(node.content ?? []), empty, empty] }] : [node]
  );
  const judgement = judge({
    added: [],
    deleted: [],
    fixture: expectationOf(list.pm_json),
    surfaces: [{ name: "stored", tree: padded }],
  });
  expect(judgement).toMatchObject({ duplicated: [], extra: [], lost: [], verdict: "no loss" });
});

test("A1 held twice in the header, none deleted: A1 duplicated; the measured AA1 and AA2 fail the two header deletes' placement", () => {
  const twice = rewrite(table.pm_json, (node) =>
    node.type === "paragraph" && textOf(node) === "H1"
      ? [
          {
            ...node,
            content: [
              ...(node.content ?? []),
              { text: " ", type: "text" },
              { marks: [strong], text: "A1", type: "text" },
            ],
          },
        ]
      : [node]
  );
  const whole = judge({
    added: [],
    deleted: [],
    fixture: expectationOf(table.pm_json),
    surfaces: [{ name: "stored", tree: twice }],
  });
  expect(whole.lost).toEqual([]);
  expect(whole.duplicated.map(({ kind, text }) => ({ kind, text }))).toEqual([
    { kind: "word", text: "A1" },
  ]);

  // The measured header: both writers deleted the header row, and each inserted its own promoted
  // copy of the first body row, so each header cell holds a strong `A` before the cell it copied.
  const measured = promotedTable([{ marks: [strong], text: "A", type: "text" }]);
  expect(expectationOf(measured).words).toEqual(["Intro", "AA1", "AA2", "B1", "B2"]);
  const merged = judge({
    added: [],
    deleted: [deleting(["H1", "H2"]), deleting(["H1", "H2"])],
    fixture: expectationOf(table.pm_json),
    surfaces: [{ name: "stored", tree: measured }],
  });
  expect(merged.lost).toEqual([]);
  expect(merged.duplicated.map(({ kind, text, within }) => ({ kind, text, within }))).toEqual([
    { kind: "fragment", text: "A", within: "AA1" },
    { kind: "fragment", text: "A", within: "AA2" },
  ]);
  // The judge finds every word somewhere; the placement wants each header cell exactly once.
  const header = placementFor("T-two-header-deletes", "a-first");
  expect(placementOf(measured, header)).toEqual([
    { detail: 'the cell at row 0, column 0 reads "AA1" where "A1" was wanted', kind: "text" },
    {
      detail:
        'the table reads [["‹target›","AA2"],["B1","B2"]] where [["‹target›","A2"],["B1","B2"]] was wanted',
      kind: "table shape",
    },
  ]);
  expect(placementOf(promotedTable([]), header)).toEqual([]);
  const unmarked = rewrite(promotedTable([]), (node) =>
    node.text === "A1" ? [{ text: "A1", type: "text" }] : [node]
  );
  expect(failureKinds(unmarked, header)).toEqual(["mark"]);
});

test("a word missing on one process's read alone, none deleted: a loss naming that process", () => {
  const withoutBravo = rewrite(list.pm_json, (node) =>
    node.type === "paragraph" && textOf(node) === "BRAVO" ? [] : [node]
  );
  expect(
    losses([
      { name: "live:a", process: "a", tree: list.pm_json },
      { name: "live:b", process: "b", tree: withoutBravo },
    ])
  ).toEqual([{ kind: "word", process: "b", surface: "live:b", what: "BRAVO" }]);
});

test("KEPT missing after the header row's delete, the header row's words deleted by A: a loss of KEPT", () => {
  const judgement = judge({
    added: ["KEPT"],
    deleted: [deleting(["H1", "H2"])],
    fixture: expectationOf(table.pm_json),
    surfaces: [{ name: "stored", tree: promotedTable([]) }],
  });
  expect(judgement.lost.map(({ kind, surface, what }) => ({ kind, surface, what }))).toEqual([
    { kind: "word", surface: "stored", what: "KEPT" },
  ]);
});

test("a surface that refused its read holds nothing of the fixture: each word, mark and box state is lost there", () => {
  expect<unknown>(
    losses([
      { name: "stored", tree: list.pm_json },
      { name: "reader:b", process: "b", refused: "the socket closed 4409 outside the schema" },
    ])
  ).toEqual([
    ...["Intro", "ALPHA", "BRAVO", "CHARLIE", "DELTA"].map((what) => ({
      kind: "word",
      process: "b",
      surface: "reader:b",
      what,
    })),
    { kind: "mark", process: "b", surface: "reader:b", what: "strong of DELTA" },
    {
      kind: "box",
      process: "b",
      surface: "reader:b",
      what: "checked=true of the item holding ALPHA BRAVO CHARLIE DELTA",
    },
  ]);
});

test("KEPT carried into the promoted header's first cell, strong like A1: placed, in every order of both header-row cases", () => {
  for (const order of ["a-first", "b-first", "both-local"] as const) {
    expect(placementOf(promotedWithKept, placementFor("T-menu-delete-type", order))).toEqual([]);
  }
  for (const order of ["api-while-held", "page-before-api"] as const) {
    expect(placementOf(promotedWithKept, placementFor("T-api-delete-row", order))).toEqual([]);
  }
});

test("KEPT carried into the cell below A1's: the wrong cell", () => {
  const placement = placementFor("T-menu-delete-type", "a-first");
  const wrong = typedAt(promotedTable([]), "B1", "before", [keptRun]);
  expect(placementOf(wrong, placement)[0]).toEqual({
    detail: "KEPT stands in the cell at row 1, column 0, not in the cell at row 0, column 0",
    kind: "wrong target",
  });
  expect(failureKinds(wrong, placement)).toEqual(["wrong target", "table shape"]);
});

test("the promoted header's first cell reading A1KEPT: the same words in another order", () => {
  const reversed = typedAt(promotedTable([]), "A1", "after", [strongKept]);
  expect(failureKinds(reversed, placementFor("T-menu-delete-type", "a-first"))).toEqual(["order"]);
});

test("KEPT carried without its strong mark, strong on half of it, or with another mark: a mark of KEPT", () => {
  const placement = placementFor("T-menu-delete-type", "a-first");
  const half: DocumentJSON[] = [
    { marks: [strong], text: "KE", type: "text" },
    { text: "PT", type: "text" },
  ];
  const extra: DocumentJSON = { marks: [{ type: "em" }, strong], text: "KEPT", type: "text" };
  for (const runs of [[keptRun], half, [extra]]) {
    const failures = placementOf(typedAt(promotedTable([]), "A1", "before", runs), placement);
    expect(failures.map(({ kind }) => kind)).toEqual(["mark"]);
    expect(failures[0]?.detail).toStartWith("KEPT in the cell at row 0, column 0 carries");
  }
});

test("KEPT that carries the editor's authorship mark beside strong: placed; without strong: still a mark of KEPT", () => {
  const placement = placementFor("T-menu-delete-type", "a-first");
  const authored: DocumentMarkJSON = {
    attrs: { by: "human:bob", id: null },
    type: "proofAuthored",
  };
  const typedBy = (marks: DocumentMarkJSON[]) =>
    typedAt(promotedTable([]), "A1", "before", [{ marks, text: "KEPT", type: "text" }]);
  expect(placementOf(typedBy([authored, strong]), placement)).toEqual([]);
  const unstrong = placementOf(typedBy([authored]), placement);
  expect(unstrong.map(({ kind }) => kind)).toEqual(["mark"]);
  expect(unstrong[0]?.detail).toContain("carries K no mark");
});

test("KEPT in the promoted header and again in a paragraph after the table: a duplicate outside the target", () => {
  const again: DocumentJSON = { content: [keptRun], type: "paragraph" };
  const twice = { ...promotedWithKept, content: [...(promotedWithKept.content ?? []), again] };
  expect(placementOf(twice, placementFor("T-menu-delete-type", "a-first"))).toEqual([
    {
      detail:
        'KEPT stands 2 times where 1 was wanted: in the cell at row 0, column 0, the paragraph "KEPT"',
      kind: "duplicate",
    },
  ]);
});

test("the promoted row left a body row: no header row", () => {
  const bodyOnly = rewrite(promotedWithKept, (node) =>
    node.type === "table_header_row" || node.type === "table_header"
      ? [{ ...node, type: node.type === "table_header" ? "table_cell" : "table_row" }]
      : [node]
  );
  const placement = placementFor("T-menu-delete-type", "a-first");
  expect(failureKinds(bodyOnly, placement)).toEqual(["header rows"]);
});

test("an empty row left after the header row's delete: the table's shape", () => {
  const emptyCell: DocumentJSON = { content: [{ type: "paragraph" }], type: "table_cell" };
  const emptyRow: DocumentJSON = { content: [emptyCell, emptyCell], type: "table_row" };
  const padded = rewrite(promotedWithKept, (node) =>
    node.type === "table" ? [{ ...node, content: [...(node.content ?? []), emptyRow] }] : [node]
  );
  const placement = placementFor("T-menu-delete-type", "a-first");
  expect(failureKinds(padded, placement)).toEqual(["table shape"]);
});

test("the table gone, or there twice: no target, or two", () => {
  const placement = placementFor("T-menu-delete-type", "a-first");
  const gone = rewrite(promotedWithKept, (node) => (node.type === "table" ? [] : [node]));
  expect(failureKinds(gone, placement)).toEqual(["missing target"]);
  const content = promotedWithKept.content ?? [];
  const twice = { ...promotedWithKept, content: [...content, ...content.slice(1)] };
  expect(failureKinds(twice, placement)).toEqual(["duplicated target"]);
});

test("KEPT at the end of KTARGET, nested by the Tab: placed, in every order", () => {
  for (const order of ["a-first", "b-first", "both-local"] as const) {
    expect(placementOf(nestedTyped, placementFor("K-tab", order))).toEqual([]);
    expect(placementOf(flatTyped, placementFor("K-shift-tab", order))).toEqual([]);
  }
});

test("KEPT carried into KFIRST: the wrong item", () => {
  const placement = placementFor("K-tab", "a-first");
  const wrong = typedAt(kNested.pm_json, "KFIRST", "after", [keptRun]);
  expect(placementOf(wrong, placement)[0]).toEqual({
    detail: 'KEPT stands in the item "KFIRSTKEPT", not in the item "KTARGET"',
    kind: "wrong target",
  });
  expect(failureKinds(wrong, placement)).toEqual(["wrong target", "list shape"]);
});

test("the Tab, the Shift-Tab or the retype undone while KEPT stays: the list's shape", () => {
  const tab = placementFor("K-tab", "a-first");
  const shiftTab = placementFor("K-shift-tab", "a-first");
  const retype = placementFor("K-set-markup", "a-first");
  expect(failureKinds(flatTyped, tab)).toEqual(["list shape"]);
  expect(failureKinds(nestedTyped, shiftTab)).toEqual(["list shape"]);
  expect(failureKinds(flatTyped, retype)).toEqual(["list shape"]);
});

test("the moved item's box changed: the checked state", () => {
  const boxed = (checked: boolean | null) =>
    rewrite(nestedTyped, (node) =>
      node.type === "list_item" && textOf(node.content?.[0] ?? node) === "KTARGETKEPT"
        ? [{ ...node, attrs: { ...node.attrs, checked } }]
        : [node]
    );
  expect(failureKinds(boxed(false), placementFor("K-tab", "a-first"))).toEqual(["checked"]);
  const task: PlacementExpectation = {
    item: "KTARGET",
    list: {
      items: [
        {
          checked: null,
          list: { items: [{ checked: true, text: "KTARGETKEPT" }], type: "bullet_list" },
          text: "KFIRST",
        },
        { checked: null, text: "KLAST" },
      ],
      type: "bullet_list",
    },
    words: [
      { marks: [], word: "KTARGET" },
      { marks: [], word: "KEPT" },
    ],
  };
  expect(placementOf(boxed(true), task)).toEqual([]);
  expect(placementOf(boxed(false), task)).toEqual([
    {
      detail: 'the item "KTARGETKEPT" reads unchecked where checked was wanted',
      kind: "checked",
    },
  ]);
  expect(failureKinds(boxed(null), task)).toEqual(["checked"]);
});

test("KTARGET moved by the Tab and also left in place, or gone: two targets, or none", () => {
  const placement = placementFor("K-tab", "a-first");
  const [intro, outer] = nestedTyped.content ?? [];
  const [first, last] = outer?.content ?? [];
  const left = kBullet.pm_json.content?.[1]?.content?.[1];
  if (intro === undefined || outer === undefined || first === undefined || last === undefined) {
    throw new Error("witness-K-nested holds no Intro and list of two items");
  }
  if (left === undefined) throw new Error("witness-K-bullet holds no item 2");
  const twice = { ...nestedTyped, content: [intro, { ...outer, content: [first, left, last] }] };
  expect(failureKinds(twice, placement)).toEqual(["duplicated target"]);
  const gone = rewrite(nestedTyped, (node) =>
    node.type === "list_item" && textOf(node.content?.[0] ?? node) === "KTARGETKEPT" ? [] : [node]
  );
  expect(failureKinds(gone, placement)).toEqual(["missing target"]);
});

test("KEPT typed again into Intro: a duplicate outside the list", () => {
  const again = typedAt(nestedTyped, "Intro", "after", [keptRun]);
  expect(failureKinds(again, placementFor("K-tab", "a-first"))).toEqual(["duplicate"]);
});

test("fixture replaces carry KEPT into item 2 in both orders", () => {
  for (const order of ["api-while-held", "page-before-api"] as const) {
    const carried = placementFor("K-markdown-replace", order);
    expect(placementOf(flatTyped, carried)).toEqual([]);
    expect(failureKinds(kBullet.pm_json, carried)).toEqual(["text"]);
  }
});

test("rewriting item 2 deletes KEPT in both orders", () => {
  const rewritten = fixture("witness-K-ordered-rewritten").pm_json;
  const keptThere = typedAt(rewritten, "KREWRITTEN", "after", [keptRun]);
  for (const order of ["api-while-held", "page-before-api"] as const) {
    const deletion = placementFor("K-markdown-replace-rewrite", order);
    expect(placementOf(rewritten, deletion)).toEqual([]);
    expect(failureKinds(keptThere, deletion)).toEqual(["list shape", "deleted word kept"]);
    expect(placementOf(keptThere, deletion)).toContainEqual({
      detail: 'KEPT, which this order deletes on purpose, stands in the item "KREWRITTENKEPT"',
      kind: "deleted word kept",
    });
  }
});

test("a placement whose words do not make up its target's text, or whose list names no target, is refused", () => {
  const placement = placementFor("K-tab", "a-first");
  const misspelt = { ...placement, words: [{ marks: [], word: "KEPT" }] };
  expect(() => placementOf(nestedTyped, misspelt)).toThrow("do not make up its text");
  const nowhere = { ...placement, item: "KNONE" };
  expect(() => placementOf(nestedTyped, nowhere)).toThrow("items starting with");
});

test("a paragraph placement holds the typist's word only in its own place among the document's blocks", () => {
  const placement: PlacementExpectation = {
    blocks: ["PFIRST", "PLAST", "PTARGETKEPT"],
    paragraph: "PTARGET",
    words: [
      { marks: [], word: "PTARGET" },
      { marks: [], word: "KEPT" },
    ],
  };
  const paragraph = (text: string): DocumentJSON => ({
    content: [{ text, type: "text" }],
    type: "paragraph",
  });
  const doc = (...texts: string[]): DocumentJSON => ({
    content: texts.map(paragraph),
    type: "doc",
  });
  expect(placementOf(doc("PFIRST", "PLAST", "PTARGETKEPT"), placement)).toEqual([]);
  expect(placementOf(doc("PFIRST", "PTARGETKEPT", "PLAST"), placement)).toEqual([
    {
      detail:
        'the document\'s top-level blocks read "PFIRST" | ‹target› | "PLAST" where "PFIRST" | "PLAST" | ‹target› was wanted',
      kind: "document shape",
    },
  ]);
  expect(failureKinds(doc("PFIRST", "PLASTKEPT", "PTARGET"), placement)).toEqual([
    "wrong target",
    "document shape",
  ]);
  expect(failureKinds(doc("PFIRST", "PLAST", "PTARGET"), placement)).toEqual(["text"]);
  expect(failureKinds(doc("PTARGET", "PLAST", "PTARGETKEPT"), placement)).toEqual([
    "duplicated target",
  ]);
  const nowhere = { ...placement, paragraph: "PNONE" };
  expect(() => placementOf(doc("PFIRST", "PLAST", "PTARGETKEPT"), nowhere)).toThrow(
    "blocks starting with"
  );
});

/** `tree` as a Yjs document holds it: y-prosemirror writes no node attribute whose value is null
 *  (`createTypeFromElementNode`, `y-prosemirror/src/plugins/sync-plugin.js:878`); it reads a mark
 *  it stored with no attribute as one whose attributes are empty, which `Node.toJSON()` writes as
 *  none; and a text's marks are a set, which ProseMirror orders by its schema and a Yjs text by
 *  its formats, so they are compared by type. Block ids and every other attribute stand. */
function asYjsHoldsIt(tree: DocumentJSON): DocumentJSON {
  const attrs = Object.entries(tree.attrs ?? {}).filter(([, value]) => value !== null);
  const marks = (tree.marks ?? [])
    .map((mark) => (Object.keys(mark.attrs ?? {}).length === 0 ? { type: mark.type } : mark))
    .sort((a, b) => a.type.localeCompare(b.type));
  const content = tree.content ?? [];
  return {
    type: tree.type,
    ...(attrs.length === 0 ? {} : { attrs: Object.fromEntries(attrs) }),
    ...(tree.text === undefined ? {} : { text: tree.text }),
    ...(marks.length === 0 ? {} : { marks }),
    ...(content.length === 0 ? {} : { content: content.map(asYjsHoldsIt) }),
  };
}

test("the stored read of every fixture's Yjs update is that fixture's tree, block ids included", () => {
  expect(pmdocFixtures.length).toBeGreaterThan(300);
  for (const entry of pmdocFixtures) {
    expect({ name: entry.name, tree: asYjsHoldsIt(storedTree(entry)) }).toEqual({
      name: entry.name,
      tree: asYjsHoldsIt(entry.pm_json),
    });
  }
});

test("an exact one-paragraph cell rule yields not producible, not a content-loss judgement", () => {
  const rule: CellContentRule = {
    content: "paragraph",
    oneParagraph: true,
    twoParagraphs: false,
  };
  const result = judgeNotProducible("merge-base-source", [rule, rule]);
  expect(result.verdict).toBe("not producible");
  expect(result.source).toBe("merge-base-source");
  expect(result.reason).toContain("At source merge-base-source");
  expect(result.reason).toContain("No transaction or raw Yjs frame was attempted");
  expect(result.reason).toContain("no content-loss conclusion");
  expect(Object.hasOwn(result, "lost")).toBe(false);
  expect(Object.hasOwn(result, "surfaces")).toBe(false);
});

test("the schema result refuses absent evidence or a rule that can admit two paragraphs", () => {
  const rule: CellContentRule = {
    content: "paragraph",
    oneParagraph: true,
    twoParagraphs: false,
  };
  expect(() => judgeNotProducible("", [rule])).toThrow("source commit");
  expect(() => judgeNotProducible("source", [])).toThrow("no longer establishes");
  expect(() =>
    judgeNotProducible("source", [{ ...rule, content: "paragraph+", twoParagraphs: true }])
  ).toThrow("no longer establishes");
  expect(() => judgeNotProducible("source", [rule, { ...rule, twoParagraphs: true }])).toThrow(
    "no longer establishes"
  );
  expect(() => judgeNotProducible("source", [{ ...rule, oneParagraph: false }])).toThrow(
    "no longer establishes"
  );
});

test("a box the page deliberately toggled is expected flipped, not lost; a stale copy still loses the changed box", () => {
  const entry = witnessCases.find(({ id }) => id === "K-tab-toggle");
  if (entry === undefined) throw new Error("no task-toggle case");
  const before = fixture(entry.seed).pm_json;
  const changed = rewrite(before, (node) =>
    node.type === "list_item" && textOf(node.content?.[0] ?? node) === "KTARGET"
      ? [{ ...node, attrs: { ...node.attrs, checked: true } }]
      : [node]
  );
  const change = netChange(entry.steps);
  const judged = (tree: DocumentJSON) =>
    judge({ ...change, fixture: entry.fixture, surfaces: [{ name: "stored", tree }] });
  expect(judged(changed).verdict).toBe("no loss");
  expect(judged(before).lost.map(({ kind, what }) => ({ kind, what }))).toEqual([
    { kind: "box", what: "checked=true of the item holding KTARGET" },
  ]);
  // Without the explicit toggle the changed box would be counted as a loss of its old state.
  expect(
    judge({
      added: [],
      deleted: [],
      fixture: entry.fixture,
      surfaces: [{ name: "stored", tree: changed }],
    }).lost
  ).toContainEqual(expect.objectContaining({ kind: "box" }));
});

test("a typed word undone is not still expected, and Redo expects it back exactly once", () => {
  const typed = { adds: ["KEPT"], deletes: NOTHING };
  const undo = { adds: [], deletes: deleting(["KEPT"]) };
  const redo = { adds: ["KEPT"], deletes: NOTHING };
  const original = expectationOf(kBullet.pm_json);
  const undone = netChange([typed, undo]);
  expect(expected(original, undone.deleted, undone.added)).toEqual(original);
  expect(
    judge({ ...undone, fixture: original, surfaces: [{ name: "stored", tree: kBullet.pm_json }] })
      .verdict
  ).toBe("no loss");
  const redone = netChange([typed, undo, redo]);
  expect(redone.added).toEqual(["KEPT"]);
  expect(
    judge({ ...redone, fixture: original, surfaces: [{ name: "stored", tree: flatTyped }] }).verdict
  ).toBe("no loss");
  expect(
    judge({
      ...redone,
      fixture: original,
      surfaces: [{ name: "stored", tree: kBullet.pm_json }],
    }).lost.map(({ what }) => what)
  ).toEqual(["KEPT"]);
});
