import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { type OrderId, witnessCases, witnessControls } from "../witness/cases";
import { type ControlResult, compareControls } from "../witness/compare-controls";
import { carriedIdFailures, keptRetypeIdFailures } from "../witness/control-ids";
import { emptyRecord, type WitnessRecord } from "../witness/record";
import type { StoredState } from "../witness/shadow";
import { rowLimit, runBounded } from "./bounded-subprocess";

const directory = temporaryDirectory("witness-compare-controls-");
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

function stored(tree: DocumentJSON): StoredState {
  return {
    above: 0,
    checkpoint: null,
    head: 1,
    pending: false,
    rows: [],
    snapshots: 0,
    state: "AAA=",
    tree,
  };
}

function record(retype = false): WitnessRecord {
  const id = retype ? "control:K-markdown-replace:api-alone" : "control:K-tab:B-alone";
  const witnessCase = witnessControls.find((candidate) => candidate.id === id);
  if (witnessCase === undefined) throw new Error(`no control ${id}`);
  const result = emptyRecord(witnessCase, "alone", "", "");
  const seed = fixture("witness-K-bullet").pm_json;
  // The API's replace that changes only the list's type gives the new outer list a fresh ID.
  const [intro, list, ...rest] = seed.content ?? [];
  const final: DocumentJSON =
    retype && intro !== undefined && list !== undefined
      ? {
          ...seed,
          content: [intro, { ...list, attrs: { ...list.attrs, blockId: "fresh-list" } }, ...rest],
        }
      : seed;
  result.stored = { seed: stored(structuredClone(seed)), final: stored(structuredClone(final)) };
  result.markdown = {
    a: {
      live: { status: 200, markdown: fixture("witness-K-bullet").markdown },
      newest: { status: 200, markdown: fixture("witness-K-bullet").markdown },
    },
  };
  return result;
}

/** Change block IDs only, without changing which blocks or text the comparison reads. */
function differentIds(tree: DocumentJSON): DocumentJSON {
  const id = tree.attrs?.blockId;
  return {
    ...tree,
    ...(typeof id === "string" ? { attrs: { ...tree.attrs, blockId: `new-${id}` } } : {}),
    ...(tree.content === undefined ? {} : { content: tree.content.map(differentIds) }),
  };
}

/** The result of a row whose first difference holds `text`. */
function differs(text: string): ControlResult {
  return { difference: expect.stringContaining(text), kind: "different" };
}

test("compare-controls: equal stored trees and Markdown bytes read same", () => {
  const control = record();
  const compared = compareControls([control], [structuredClone(control)]);
  expect(compared.map(({ result }) => result)).toEqual([{ kind: "same" }]);
});

test("compare-controls: a masked block ID difference is ignored", () => {
  const head = record();
  const base = structuredClone(head);
  if (base.stored.final === null) throw new Error("no final tree");
  base.stored.final = { ...base.stored.final, tree: differentIds(base.stored.final.tree) };
  expect(compareControls([head], [base])[0]?.result).toEqual({ kind: "same" });
});

test("compare-controls: one Markdown byte differs even when the rendered tree would not", () => {
  const head = record();
  const base = structuredClone(head);
  base.markdown.a = {
    live: { status: 200, markdown: `${fixture("witness-K-bullet").markdown}\n` },
    newest: base.markdown.a?.newest ?? null,
  };
  expect(compareControls([head], [base])[0]?.result).toEqual(differs("markdown.a.live: byte"));
});

test("compare-controls: a kept retype ID differing from head's seed fails, not base's fresh IDs", () => {
  const head = record(true);
  const base = structuredClone(head);
  if (base.stored.final === null || head.stored.final === null) throw new Error("no final tree");
  base.stored.final = { ...base.stored.final, tree: differentIds(base.stored.final.tree) };
  expect(compareControls([head], [base])[0]?.result).toEqual({ kind: "same" });
  head.stored.final = { ...head.stored.final, tree: differentIds(head.stored.final.tree) };
  expect(compareControls([head], [base])[0]?.result).toEqual(differs("kept blockId"));
});

test("compare-controls: controls missing from either side fail and a changed stored word fails", () => {
  const head = record();
  expect(compareControls([head], [])[0]?.result).toEqual({
    difference: "missing from merge-base",
    kind: "different",
  });
  expect(compareControls([], [head])[0]?.result).toEqual({
    difference: "missing from head",
    kind: "different",
  });
  const base = structuredClone(head);
  base.stored.final = stored({ type: "doc", content: [] });
  expect(compareControls([head], [base])[0]?.result).toEqual(differs("stored.final.tree"));
});

/** A two-writer row of case `id` in `order` whose stored trees and Markdown are its seed's. */
function caseRecord(id: string, order: OrderId): WitnessRecord {
  const witnessCase = witnessCases.find((candidate) => candidate.id === id);
  if (witnessCase === undefined) throw new Error(`no case ${id}`);
  const result = emptyRecord(witnessCase, order, "", "");
  const seed = fixture(witnessCase.seed);
  result.stored = { seed: stored(seed.pm_json), final: stored(structuredClone(seed.pm_json)) };
  const markdown = { status: 200, markdown: seed.markdown };
  result.markdown = { a: { live: markdown, newest: markdown } };
  return result;
}

test("compare-controls: an ordinary case of two writers is compared with main, a structural case is not", () => {
  const head = caseRecord("K-api-move-paragraph", "api-while-held");
  expect(compareControls([head], [structuredClone(head)])).toEqual([
    {
      control: expect.stringContaining("K-api-move-paragraph api-while-held"),
      result: { kind: "same" },
    },
  ]);
  const base = structuredClone(head);
  base.stored.final = stored({ type: "doc", content: [] });
  expect(compareControls([head], [base])[0]?.result).toEqual(differs("stored.final.tree"));
  const structural = caseRecord("K-tab-api-word", "api-while-held");
  expect(compareControls([structural], [])).toEqual([]);
});

test("compare-controls: each deliberate delete beside a typing page is compared with main", () => {
  for (const [id, order] of [
    ["T-menu-delete-last-row", "a-first"],
    ["T-api-delete-last-row", "api-while-held"],
    ["K-delete-last-item", "b-first"],
    ["K-api-delete-last-item", "page-before-api"],
  ] as const) {
    const head = caseRecord(id, order);
    expect(compareControls([head], [structuredClone(head)]), id).toEqual([
      { control: expect.stringContaining(`${id} ${order}`), result: { kind: "same" } },
    ]);
    const base = structuredClone(head);
    base.stored.final = stored({ type: "doc", content: [] });
    expect(compareControls([head], [base])[0]?.result, id).toEqual(differs("stored.final.tree"));
  }
});

/** A writer-alone control of C-programmatic as both sides record it: its step is not producible,
 *  so the row runs no step and stores no document. */
function notProducible(): WitnessRecord {
  const id = "control:C-programmatic:A-alone";
  const witnessCase = witnessControls.find((candidate) => candidate.id === id);
  if (witnessCase === undefined) throw new Error(`no control ${id}`);
  const result = emptyRecord(witnessCase, "alone", "", "");
  result.expectation = { class: "not producible", why: "the live schema cannot produce the step" };
  return result;
}

test("compare-controls: a row main cannot produce is not compared, neither same nor a difference; one the head cannot produce beside main's document differs", () => {
  const head = notProducible();
  expect(compareControls([head], [structuredClone(head)])).toEqual([
    {
      control: "control:C-programmatic:A-alone alone 1 process(es) @default",
      result: { kind: "not compared", why: "main cannot produce its step" },
    },
  ]);
  expect(compareControls([], [notProducible()])[0]?.result).toEqual({
    difference: "missing from head",
    kind: "different",
  });
  const base = notProducible();
  base.expectation = { class: "recorded only", why: "a single-writer control" };
  base.stored = { final: stored({ type: "doc", content: [] }), seed: null };
  expect(compareControls([head], [base])).toEqual([
    {
      control: expect.stringContaining("C-programmatic"),
      result: { difference: "stored.final: missing", kind: "different" },
    },
  ]);
});

test("retype IDs: unchanged descendants and a changed untyped nested container keep their seed IDs", () => {
  const head = record(true);
  const paragraph = (value: string, id: string): DocumentJSON => ({
    type: "paragraph",
    attrs: { blockId: id },
    content: [{ type: "text", text: value }],
  });
  const first = paragraph("KTARGET", "first");
  const container: DocumentJSON = {
    type: "blockquote",
    attrs: { blockId: "container" },
    content: [paragraph("old", "old-leaf")],
  };
  const item: DocumentJSON = {
    type: "list_item",
    attrs: { blockId: "item" },
    content: [first, container],
  };
  const list: DocumentJSON = {
    type: "bullet_list",
    attrs: { blockId: "outer" },
    content: [item],
  };
  const seed: DocumentJSON = { type: "doc", content: [list] };
  const changed = { ...container, content: [paragraph("changed", "changed-leaf")] };
  const retypedList = (content: readonly DocumentJSON[], id = "fresh-outer"): DocumentJSON => ({
    ...list,
    attrs: { blockId: id },
    content,
    type: "ordered_list",
  });
  const next: DocumentJSON = {
    ...seed,
    content: [retypedList([{ ...item, content: [first, changed] }])],
  };
  head.stored = { seed: stored(seed), final: stored(next) };
  expect(keptRetypeIdFailures(head)).toEqual([]);
  // The new outer list keeping the seed's ID is an ID the decision does not name.
  head.stored.final = stored({
    ...seed,
    content: [retypedList([{ ...item, content: [first, changed] }], "outer")],
  });
  expect(keptRetypeIdFailures(head)).toEqual([
    "doc/0: the ordered_list kept the seed's blockId outer, which no kept item names",
  ]);
  const broken = { ...changed, attrs: { blockId: "fresh-container" } };
  head.stored.final = stored({
    ...next,
    content: [retypedList([{ ...item, content: [first, broken] }])],
  });
  expect(
    keptRetypeIdFailures(head).some((failure) =>
      failure.includes("kept blockId container became fresh-container")
    )
  ).toBe(true);
});

test(
  "compare-controls command prints one line per control and exits nonzero on a difference",
  async () => {
    const headDir = join(directory, "head");
    const baseDir = join(directory, "base");
    mkdirSync(headDir);
    mkdirSync(baseDir);
    const head = record();
    const base = structuredClone(head);
    base.markdown = { a: { live: { status: 200, markdown: "different" }, newest: null } };
    writeFileSync(join(headDir, "witness-control.json"), JSON.stringify(head));
    writeFileSync(join(baseDir, "witness-control.json"), JSON.stringify(base));
    const result = await runBounded({
      argv: ["bun", "e2e/witness/compare-controls.ts", headDir, baseDir],
      bound: "short",
      cwd: dispatchPackage,
      env: { PATH: process.env.PATH ?? "", TMPDIR: process.env.TMPDIR ?? directory },
      from: import.meta.url,
    });
    expect(result.code).toBe(1);
    expect(result.stdout.trim().split("\n")).toHaveLength(1);
    expect(result.stdout).toContain("markdown.a.live: byte");
  },
  rowLimit("short")
);

test(
  "compare-controls command exits 3, not a difference's 1, where neither side holds a control",
  async () => {
    const headDir = join(directory, "empty-head");
    const baseDir = join(directory, "empty-base");
    mkdirSync(headDir);
    mkdirSync(baseDir);
    const result = await runBounded({
      argv: ["bun", "e2e/witness/compare-controls.ts", headDir, baseDir],
      bound: "short",
      cwd: dispatchPackage,
      env: { PATH: process.env.PATH ?? "", TMPDIR: process.env.TMPDIR ?? directory },
      from: import.meta.url,
    });
    expect(result.code).toBe(3);
    expect(result.stdout).toBe("");
    expect(result.stderr).toContain("no control in either records directory");
  },
  rowLimit("short")
);

test(
  "compare-controls command lists a row main cannot produce as not compared: beside a row the same on both sides it exits 0, alone 3",
  async () => {
    const run = async (name: string, records: readonly WitnessRecord[]) => {
      const headDir = join(directory, `${name}-head`);
      const baseDir = join(directory, `${name}-base`);
      mkdirSync(headDir);
      mkdirSync(baseDir);
      records.forEach((each, index) => {
        writeFileSync(join(headDir, `witness-${index}.json`), JSON.stringify(each));
        writeFileSync(join(baseDir, `witness-${index}.json`), JSON.stringify(each));
      });
      return runBounded({
        argv: ["bun", "e2e/witness/compare-controls.ts", headDir, baseDir],
        bound: "short",
        cwd: dispatchPackage,
        env: { PATH: process.env.PATH ?? "", TMPDIR: process.env.TMPDIR ?? directory },
        from: import.meta.url,
      });
    };
    const notCompared =
      "control:C-programmatic:A-alone alone 1 process(es) @default: not compared, main cannot produce its step";
    const beside = await run("beside", [notProducible(), record()]);
    expect(beside.code).toBe(0);
    expect(beside.stdout.trim().split("\n")).toEqual([
      notCompared,
      "control:K-tab:B-alone alone 1 process(es) @default: same",
    ]);
    const alone = await run("alone", [notProducible()]);
    expect(alone.code).toBe(3);
    expect(alone.stdout.trim()).toBe(notCompared);
    expect(alone.stderr).toContain("no control in either records directory that main can produce");
  },
  rowLimit("short")
);

test("a carried word's textblock and list item keep the seed's block IDs on every tree surface", () => {
  const seed = fixture("witness-K-bullet").pm_json;
  // The ordered list a retype leaves, KEPT carried into item 2.
  const retyped = (itemId: string, paragraphId: string): DocumentJSON => {
    const [intro, list] = seed.content ?? [];
    const [first, target, ...rest] = list?.content ?? [];
    const paragraph = target?.content?.[0];
    if (intro === undefined || list === undefined || first === undefined) {
      throw new Error("the seed holds no list");
    }
    if (target === undefined || paragraph === undefined) throw new Error("no item 2");
    const kept: DocumentJSON = {
      ...target,
      attrs: { ...target.attrs, blockId: itemId },
      content: [
        {
          ...paragraph,
          attrs: { ...paragraph.attrs, blockId: paragraphId },
          content: [{ type: "text", text: "KTARGETKEPT" }],
        },
      ],
    };
    return {
      ...seed,
      content: [intro, { ...list, type: "ordered_list", content: [first, kept, ...rest] }],
    };
  };
  const item = seed.content?.[1]?.content?.[1];
  const itemId = String(item?.attrs?.blockId);
  const paragraphId = String(item?.content?.[0]?.attrs?.blockId);
  const kept = retyped(itemId, paragraphId);
  expect(carriedIdFailures(seed, [{ name: "stored", tree: kept }], "KTARGET", "KEPT")).toEqual([]);
  expect(
    carriedIdFailures(
      seed,
      [
        { name: "stored", tree: kept },
        { name: "page:B", tree: retyped("fresh-item", paragraphId) },
        { name: "reader:a", tree: retyped(itemId, "fresh-paragraph") },
      ],
      "KTARGET",
      "KEPT"
    )
  ).toEqual([
    `page:B: the list item holding KEPT has blockId fresh-item, not ${itemId}`,
    `reader:a: the textblock holding KEPT has blockId fresh-paragraph, not ${paragraphId}`,
  ]);
  expect(carriedIdFailures(seed, [{ name: "stored", tree: seed }], "KTARGET", "KEPT")).toEqual([
    "stored: 0 blocks hold KEPT",
  ]);
});
