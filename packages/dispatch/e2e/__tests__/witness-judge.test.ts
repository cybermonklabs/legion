import { expect, test } from "bun:test";
import type { DocumentJSON, DocumentMarkJSON } from "@legion/proof-editor/document-json";

import { fixture, pmdocFixtures } from "../../web/src/__tests__/pmdoc-fixtures";
import {
  type CellContentRule,
  type Deletion,
  expectationOf,
  judge,
  judgeNotProducible,
  NOTHING,
  type SurfaceRead,
} from "../witness/judge";
import { docOf, treeOf } from "../witness/shadow";

// The witness's loss judge (e2e/witness/judge.ts), one row for each line of the plan's "The
// judge's table", over trees of the corpus's witness seeds changed as a surface would show them.
// The fixture each row judges against is the seed's own reading (`expectationOf`), and the stored
// surface is the seed's Yjs update read as the witness reads storage (`shadow.treeOf`). The row
// of the measured duplicate builds the header the planning probe measured, `**A**` + `**A1**`,
// whose text is `AA1`: `A1` is kept there and the `A` is a duplicated fragment. The last row
// holds `shadow.treeOf` to every fixture of the corpus: it writes y-prosemirror's
// `yDocToProsemirrorJSON` over the `Y` Node can load, so the fixture table's own trees are what
// it must read back.

const list = fixture("witness-L-checked-bullet-list-only");
const emptied = fixture("witness-L-checked-none-only");
const table = fixture("witness-T-header-delete-type");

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

test("A1 held twice in the header, none deleted: no loss, A1 duplicated", () => {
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
  expect(merged.verdict).toBe("no loss");
  expect(merged.duplicated.map(({ kind, text, within }) => ({ kind, text, within }))).toEqual([
    { kind: "fragment", text: "A", within: "AA1" },
    { kind: "fragment", text: "A", within: "AA2" },
  ]);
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
