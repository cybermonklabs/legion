import { expect, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { witnessCases } from "../witness/cases";
import { measuredPlacement, measureMergeBase, wordsOf } from "../witness/measure-merge-base";
import { placementOf } from "../witness/placement";
import { emptyRecord, type WitnessRecord } from "../witness/record";

const paragraph = (...runs: [string, string[]][]): DocumentJSON => ({
  type: "paragraph",
  content: runs.map(([text, marks]) => ({
    type: "text",
    text,
    ...(marks.length === 0 ? {} : { marks: marks.map((type) => ({ type })) }),
  })),
});

test("a measured word is a run of non-space characters with the same marks", () => {
  expect(wordsOf(paragraph(["KTARGET", ["strong"]], ["KEPT", []], [" TAIL", ["strong"]]))).toEqual([
    { marks: ["strong"], word: "KTARGET" },
    { marks: [], word: "KEPT" },
    { marks: ["strong"], word: "TAIL" },
  ]);
  expect(wordsOf(paragraph(["A1", ["proofAuthored", "strong"]]))).toEqual([
    { marks: ["strong"], word: "A1" },
  ]);
});

/** A merge-base record of `id` in `order` whose stored tree is `tree`, with each surface showing
 *  `lost`. */
function baseRecord(id: string, order: string, tree: DocumentJSON, lost: string[]): WitnessRecord {
  const witnessCase = witnessCases.find((candidate) => candidate.id === id);
  if (witnessCase === undefined) throw new Error(`no case ${id}`);
  const record = emptyRecord(witnessCase, order as never, "", "");
  const state = { above: 0, checkpoint: null, head: 1, pending: false, rows: [], snapshots: 0 };
  record.stored = { final: { ...state, state: "AAA=", tree }, seed: null };
  record.expectation = { class: "recorded only", why: "unmeasured" };
  record.judgement = {
    duplicated: [],
    extra: [],
    lost: ["stored", "live:a"].flatMap((surface) =>
      lost.map((loss) => {
        const [kind = "", ...what] = loss.split(" ");
        return { kind, surface, what: what.join(" ") };
      })
    ),
    surfaces: ["stored", "live:a"],
    verdict: lost.length === 0 ? "no loss" : "loss",
  } as unknown as WitnessRecord["judgement"];
  return record;
}

test("main's result is read in the shape of the head's placement, and every record is held to it", () => {
  const tree = fixture("witness-K-nested").pm_json;
  const head = witnessCases.find((entry) => entry.id === "K-tab-strong")?.placement?.["a-first"];
  if (head === undefined) throw new Error("K-tab-strong names no a-first placement");
  const measured = measuredPlacement(tree, head);
  expect(measured).toMatchObject({
    item: "KTARGET",
    list: {
      items: [
        { checked: null, list: { items: [{ checked: null, text: "KTARGET" }] }, text: "KFIRST" },
        { checked: null, text: "KLAST" },
      ],
      type: "bullet_list",
    },
    words: [{ marks: [], word: "KTARGET" }],
  });
  expect(placementOf(tree, measured)).toEqual([]);
  const results = measureMergeBase([
    baseRecord("K-tab-strong", "a-first", tree, ["word KEPT"]),
    baseRecord("K-tab-strong", "a-first", structuredClone(tree), ["word KEPT"]),
  ]);
  expect([...results.keys()]).toEqual(["K-tab-strong a-first"]);
  expect(results.get("K-tab-strong a-first")?.lost).toEqual(["word KEPT"]);
  // Two records of one case and order that disagree on main's result give it none.
  expect(() =>
    measureMergeBase([
      baseRecord("K-tab-strong", "a-first", tree, ["word KEPT"]),
      baseRecord("K-tab-strong", "a-first", tree, []),
    ])
  ).toThrow("two records disagree");
});

test("a known loss's records give main's losses, duplicates and extras, and a case that names no placement and is no known loss gives none", () => {
  const tree = fixture("witness-L-checked-bullet-list-only").pm_json;
  const lost = ["mark strong of DELTA", "word CHARLIE", "word DELTA"];
  const results = measureMergeBase([
    baseRecord("L-checked-bullet-list-only", "a-first", tree, lost),
    baseRecord("L-plain-none-only", "a-first", fixture("witness-L-plain-none-only").pm_json, []),
  ]);
  expect([...results]).toEqual([
    ["L-checked-bullet-list-only a-first", { duplicated: [], extra: [], lost }],
  ]);
  const alphaBack = holding(
    baseRecord("L-checked-bullet-list-only", "b-first", tree, lost),
    "extra",
    ["stored", "live:a"]
  );
  expect(measureMergeBase([alphaBack]).get("L-checked-bullet-list-only b-first")?.extra).toEqual([
    "deleted word ALPHA within ALPHA",
  ]);
  expect(() =>
    measureMergeBase([
      baseRecord("L-checked-bullet-list-only", "a-first", tree, lost),
      baseRecord("L-checked-bullet-list-only", "a-first", tree, ["word CHARLIE"]),
    ])
  ).toThrow("two records disagree");
});

/** `record` whose judgement holds on each of `surfaces` one entry of `list`: ALPHA kept, which a
 *  step deletes, or DELTA twice. */
function holding(
  record: WitnessRecord,
  list: "duplicated" | "extra",
  surfaces: readonly string[]
): WitnessRecord {
  const judgement = record.judgement;
  if (judgement === null || judgement.verdict === "not producible") throw new Error("unjudged");
  return {
    ...record,
    judgement:
      list === "extra"
        ? {
            ...judgement,
            extra: surfaces.map((surface) => ({
              kind: "deleted word" as const,
              surface,
              text: "ALPHA",
              within: "ALPHA",
            })),
          }
        : {
            ...judgement,
            duplicated: surfaces.map((surface) => ({
              kind: "word" as const,
              of: "DELTA",
              surface,
              text: "DELTA",
              within: "DELTA DELTA",
            })),
          },
  };
}

for (const list of ["extra", "duplicated"] as const) {
  test(`a known loss's records that disagree on its ${list} list, two records or one record's surfaces, give no result`, () => {
    const tree = fixture("witness-L-checked-bullet-list-only").pm_json;
    const lost = ["mark strong of DELTA", "word CHARLIE", "word DELTA"];
    const record = () => baseRecord("L-checked-bullet-list-only", "a-first", tree, lost);
    const everySurface = () => holding(record(), list, ["stored", "live:a"]);
    const agreed = measureMergeBase([everySurface(), everySurface()]);
    expect(agreed.get("L-checked-bullet-list-only a-first")?.[list]).toHaveLength(1);
    expect(() => measureMergeBase([record(), everySurface()])).toThrow("two records disagree");
    expect(() => measureMergeBase([holding(record(), list, ["stored"])])).toThrow(
      `the surfaces show different ${list} lists`
    );
  });
}
