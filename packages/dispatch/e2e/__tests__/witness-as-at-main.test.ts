import { expect, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import {
  orderedListItemKeptWhy,
  ruleOnlyItemKeptWhy,
  type WitnessCase,
  witnessCases,
  witnessControls,
} from "../witness/cases";
import { resultFailures, rowExpectation } from "../witness/expectations";
import { judge, netChange } from "../witness/judge";
import { knownLoss } from "../witness/known-losses";
import { measuredAtMergeBase } from "../witness/merge-base-results";
import { topologyOf } from "../witness/run-plan";
import { judged, misplaced, named, rowsOf } from "./witness-rows";

/** `tree` with the paragraph reading `text` taken out of the list item that holds it, and that
 *  item's box gone where `box` is false. */
function itemWithout(tree: DocumentJSON, text: string, box = true): DocumentJSON {
  const reads = (node: DocumentJSON) =>
    node.type === "paragraph" && node.content?.[0]?.text === text;
  const visit = (node: DocumentJSON): DocumentJSON => {
    if (node.content === undefined) return node;
    if (node.type === "list_item" && node.content.some(reads)) {
      return {
        ...node,
        ...(box ? {} : { attrs: { ...node.attrs, checked: null } }),
        content: node.content.filter((child) => !reads(child)),
      };
    }
    return { ...node, content: node.content.map(visit) };
  };
  return visit(tree);
}

/** Each list-item case whose deleted paragraph `main` brings back, the paragraph `main` deletes,
 *  and why every row asserts `main`'s result. */
const itemsAsAtMain = (["plain", "checked", "unchecked"] as const).flatMap((kind) => [
  { deletedAtMain: "ALPHA", id: `L-${kind}-ordered-list-only`, kind, why: orderedListItemKeptWhy },
  {
    deletedAtMain: "ALPHA",
    id: `L-${kind}-ordered-list-siblings`,
    kind,
    why: orderedListItemKeptWhy,
  },
  { deletedAtMain: "BRAVO", id: `L-${kind}-rule-only`, kind, why: ruleOnlyItemKeptWhy },
]);

/** Every row of `witnessCase` of one build, at the head and at the merge base. */
function everyRow(witnessCase: WitnessCase) {
  return rowsOf(witnessCase).flatMap((row) =>
    [false, true].map((mergeBase) => ({ ...row, mergeBase }))
  );
}

test("a list item's deleted paragraph that main brings back, beside an ordered list or a rule in the only item, is asserted as at main in every row; both deletes held is not main's document", () => {
  for (const { deletedAtMain, id, why } of itemsAsAtMain) {
    const witnessCase = named(id);
    const seed = fixture(witnessCase.seed).pm_json;
    const atMain = itemWithout(seed, deletedAtMain);
    const held = itemWithout(itemWithout(seed, "ALPHA"), "BRAVO");
    const rows = everyRow(witnessCase);
    expect(rows.map(({ order, topology }) => `${order} ${topology.processes}`)).toEqual(
      ["a-first 1", "b-first 1", "a-first 2", "b-first 2", "both-local 2"].flatMap((row) => [
        row,
        row,
      ])
    );
    for (const row of rows) {
      const wanted = rowExpectation(row);
      const where = `${id} ${row.order} ${row.topology.processes} ${row.mergeBase}`;
      expect({ class: wanted.class, why: wanted.why }, where).toEqual({
        class: "lost as at main",
        why,
      });
      expect(resultFailures(wanted, judged(witnessCase, atMain)), where).toEqual([]);
      expect(misplaced(atMain, wanted), where).toEqual([]);
      expect(misplaced(held, wanted), where).not.toEqual([]);
    }
  }
});

test("a classed list item that loses its box fails as at main: the head's rule-only item without its box, as its record judges it, and main's document without the box", () => {
  for (const { deletedAtMain, id, kind } of itemsAsAtMain) {
    if (kind === "plain") continue;
    const witnessCase = named(id);
    const seed = fixture(witnessCase.seed).pm_json;
    const unboxed = [itemWithout(seed, deletedAtMain, false)];
    if (id.endsWith("-rule-only")) {
      const tree = itemWithout(itemWithout(seed, "ALPHA", false), "BRAVO");
      const head = judged(witnessCase, tree);
      expect({
        extra: head.extra,
        lost: head.lost.map((loss) => `${loss.surface}: ${loss.kind} ${loss.what}`),
      }).toEqual({
        extra: [],
        lost: head.surfaces.map(
          (surface) =>
            `${surface}: box checked=${kind === "checked"} of the item holding no word left`
        ),
      });
      unboxed.push(tree);
    }
    for (const tree of unboxed) {
      const read = judged(witnessCase, tree);
      expect(read.lost.map((loss) => loss.kind)).toEqual(read.surfaces.map(() => "box"));
      const lost = read.lost.map((loss) => `${loss.surface}: ${loss.kind} ${loss.what}`).sort();
      for (const row of everyRow(witnessCase)) {
        expect(resultFailures(rowExpectation(row), read)).toEqual([
          `lost ${JSON.stringify(lost)}, wanted []`,
        ]);
      }
    }
  }
});

test("every other list-item case but a known loss keeps its class, and only the classed items and R7's deleted ASECOND keep main's result", () => {
  const classed = new Set(itemsAsAtMain.map(({ id }) => id));
  const others = witnessCases.filter(
    (entry) =>
      entry.className === "list-items" && !classed.has(entry.id) && !knownLoss.has(entry.id)
  );
  expect(others.map(({ id }) => id)).toContain("L-plain-rule-siblings");
  const controls = witnessControls.filter((entry) => classed.has(entry.control?.of ?? ""));
  expect(controls.map(({ control }) => control?.id)).toContain("A-alone");
  for (const entry of [...others, ...controls]) {
    for (const row of everyRow(entry)) {
      const wanted = rowExpectation(row);
      expect(wanted.class, `${entry.id} ${row.order} ${row.mergeBase}`).not.toBe("lost as at main");
      if (entry.control === undefined) {
        expect(wanted, `${entry.id} ${row.order} ${row.mergeBase}`).toEqual(
          row.mergeBase
            ? {
                class: "recorded only",
                why: "the witness child recorded no loss of this case and order at main",
              }
            : { class: "preserved", why: "no loss, less what the steps delete on purpose" }
        );
      }
    }
  }
  expect(
    witnessCases
      .filter((entry) => entry.keepsMainResult !== undefined)
      .map(({ id }) => id)
      .sort()
  ).toEqual([...classed, "K-api-move-list-delete-second"].sort());
});

test("every case knownLoss lists names no placement and has main's measured losses, duplicates and extras in every order it runs", () => {
  for (const id of knownLoss.keys()) {
    const witnessCase = named(id);
    expect(witnessCase.placement, id).toBeUndefined();
    for (const { order } of rowsOf(witnessCase)) {
      const measured = measuredAtMergeBase.get(`${id} ${order}`);
      expect(measured?.lost, `${id} ${order}`).toBeDefined();
      expect(measured?.duplicated, `${id} ${order}`).toBeDefined();
      expect(measured?.extra, `${id} ${order}`).toBeDefined();
    }
  }
});

test("a case knownLoss lists, which this change does not fix, keeps main's measured loss at the head as at the merge base, and fails where the head loses more", () => {
  const witnessCase = named("L-checked-bullet-list-only");
  const seed = fixture(witnessCase.seed).pm_json;
  const [intro] = seed.content ?? [];
  if (intro === undefined) throw new Error("the seed holds no Intro");
  const itemLost: DocumentJSON = { ...seed, content: [intro] };
  const introLostToo: DocumentJSON = { ...seed, content: [] };
  for (const row of everyRow(witnessCase)) {
    const wanted = rowExpectation(row);
    const where = `${row.order} ${row.topology.processes} ${row.mergeBase}`;
    expect({ class: wanted.class, why: wanted.why }, where).toEqual({
      class: "lost as at main",
      why:
        `as at main: knownLoss records this loss at main (${knownLoss.get(witnessCase.id)}); ` +
        "this change does not fix it, so the head loses exactly this",
    });
    expect(wanted.namedLosses, where).toEqual([
      "box checked=true of the item holding CHARLIE DELTA",
      "mark strong of DELTA",
      "word CHARLIE",
      "word DELTA",
    ]);
    expect({ duplicated: wanted.duplicated, extra: wanted.extra }, where).toEqual({
      duplicated: [],
      extra: [],
    });
    expect(resultFailures(wanted, judged(witnessCase, itemLost)), where).toEqual([]);
    expect(resultFailures(wanted, judged(witnessCase, introLostToo)), where).not.toEqual([]);
  }
});

test("a known loss's row fails where the head brings back a deleted paragraph or holds other text on one surface, or loses one thing fewer than main", () => {
  const witnessCase = named("L-checked-bullet-list-only");
  const seed = fixture(witnessCase.seed).pm_json;
  const [intro] = seed.content ?? [];
  if (intro === undefined) throw new Error("the seed holds no Intro");
  const paragraph = (text: string): DocumentJSON => ({
    content: [{ text, type: "text" }],
    type: "paragraph",
  });
  const itemLost: DocumentJSON = { ...seed, content: [intro] };
  // `reloaded:A` holds `text` beside main's document; the other two surfaces hold main's alone.
  const besideMain = (text: string) =>
    judge({
      ...netChange(witnessCase.steps),
      fixture: witnessCase.fixture,
      surfaces: [
        { name: "stored", tree: itemLost },
        { name: "reloaded:A", tree: { ...seed, content: [intro, paragraph(text)] } },
        { name: "live:b", tree: itemLost },
      ],
    });
  const alphaBack = besideMain("ALPHA");
  const zuluKept = besideMain("ZULU");
  const charlieKept = judged(witnessCase, { ...seed, content: [intro, paragraph("CHARLIE")] });
  for (const row of everyRow(witnessCase)) {
    const wanted = rowExpectation(row);
    const where = `${row.order} ${row.topology.processes} ${row.mergeBase}`;
    expect(resultFailures(wanted, alphaBack), where).toEqual([
      'extra ["reloaded:A: deleted word ALPHA within ALPHA"], wanted []',
    ]);
    expect(resultFailures(wanted, zuluKept), where).toEqual([
      'extra ["reloaded:A: other ZULU within ZULU"], wanted []',
    ]);
    expect(resultFailures(wanted, charlieKept), where).toEqual([
      `lost ${JSON.stringify(
        ["live:b", "reloaded:A", "stored"].flatMap((surface) =>
          [
            "box checked=true of the item holding CHARLIE DELTA",
            "mark strong of DELTA",
            "word DELTA",
          ].map((loss) => `${surface}: ${loss}`)
        )
      )}, wanted ${JSON.stringify(
        ["live:b", "reloaded:A", "stored"].flatMap((surface) =>
          (wanted.namedLosses ?? []).map((loss) => `${surface}: ${loss}`)
        )
      )}`,
    ]);
  }
});

test("a row of a case knownLoss lists that has no measured result refuses to assert nothing", () => {
  const witnessCase = named("L-checked-bullet-list-only");
  expect(() =>
    rowExpectation({
      case: witnessCase,
      mergeBase: false,
      order: "b-offline",
      topology: topologyOf(witnessCase, 1),
    })
  ).toThrow("no measured result names main's result, so the row would assert nothing");
});
