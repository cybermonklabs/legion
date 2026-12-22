import { expect, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { type WitnessCase, witnessCases, witnessControls } from "../witness/cases";
import { resultFailures, rowExpectation } from "../witness/expectations";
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

const orderedListAtMain =
  "as at main under R6: page A's edit is a paragraph delete, no edit of R1, R3 or R4; " +
  "LINUX-3418 makes the deleted paragraph stay deleted";
const ruleOnlyAtMain =
  "as at main under R6: page A's edit is a paragraph delete, no edit of R1, R3 or R4; " +
  "the item is left without its leading paragraph, out of scope (the repair child); " +
  "LINUX-3418 makes the deleted paragraph stay deleted";

/** Each list-item case whose deleted paragraph `main` brings back, the paragraph `main` deletes,
 *  and why every row asserts `main`'s result. */
const itemsAsAtMain = (["plain", "checked", "unchecked"] as const).flatMap((kind) => [
  { deletedAtMain: "ALPHA", id: `L-${kind}-ordered-list-only`, kind, why: orderedListAtMain },
  { deletedAtMain: "ALPHA", id: `L-${kind}-ordered-list-siblings`, kind, why: orderedListAtMain },
  { deletedAtMain: "BRAVO", id: `L-${kind}-rule-only`, kind, why: ruleOnlyAtMain },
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

test("every other list-item case keeps its class, and only the classed items and R7's deleted ASECOND keep main's result", () => {
  const classed = new Set(itemsAsAtMain.map(({ id }) => id));
  const others = witnessCases.filter(
    (entry) => entry.className === "list-items" && !classed.has(entry.id)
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
