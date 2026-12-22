import { expect, test } from "bun:test";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import {
  oneShapeControls,
  ordersOf,
  type ProducerSpec,
  producers,
  realStackControls,
  twoProcessCiCases,
  twoProcessCiControls,
  type WitnessCase,
  type WitnessClass,
  witnessCases,
  witnessControls,
} from "../witness/cases";
import { expectationOf } from "../witness/judge";
import { knownLoss } from "../witness/known-losses";

// The witness's case table (e2e/witness/cases.ts) against the plan's "Witness cases", one row for
// each of its six lines: the ids each line names are written out here, from the line's own words,
// and each row fails naming every id the table holds no case for, and every case of the line whose
// seed, steps, producers or orders differ from what the line says. The last rows hold each content
// case and control to no loss, distinguish the schema-impossible request, and tie each seed read
// from the corpus's fixture table to the words, marks and box states its case names.

const KINDS = ["plain", "checked", "unchecked"];
const BLOCKS = [
  "bullet-list",
  "ordered-list",
  "heading",
  "code",
  "quote",
  "table",
  "rule",
  "callout",
  "none",
];
const PLACES = ["only", "siblings"];
const PAGE_ORDERS = { one: ["a-first", "b-first"], two: ["a-first", "b-first", "both-local"] };
const API_ORDERS = {
  one: ["api-while-held", "page-before-api"],
  two: ["api-while-held", "page-before-api"],
};

const everyCase: readonly WitnessCase[] = [...witnessCases, ...witnessControls];
const byId = new Map(everyCase.map((entry) => [entry.id, entry]));

/** The ids of `ids` the table holds no case for. */
function missing(ids: readonly string[]): string[] {
  return ids.filter((id) => !byId.has(id));
}

/** One case as a line reads it: what it seeds, who does what, which producers, which orders. */
function shape(entry: WitnessCase) {
  return {
    id: entry.id,
    line: entry.line,
    orders: { one: [...ordersOf(entry, 1)], two: [...ordersOf(entry, 2)] },
    seed: entry.seed,
    steps: entry.steps.map((step) => ({
      adds: step.adds,
      deletes: step.deletes.words,
      producers: step.producers,
      writer: step.writer,
    })),
  };
}

function cases(ids: readonly string[]): WitnessCase[] {
  return ids.flatMap((id) => byId.get(id) ?? []);
}

test("line 5: a case for each list-kind and Tab step, the other page typing in the item", () => {
  const expected = [
    ["K-markdown-replace", "witness-K-bullet", "api", "api-markdown-replace"],
    ["K-set-markup", "witness-K-bullet", "A", "programmatic-set-node-markup"],
    ["K-tab", "witness-K-bullet", "A", "keyboard-tab"],
    ["K-shift-tab", "witness-K-nested", "A", "keyboard-shift-tab"],
  ];
  const ids = expected.map(([id]) => id ?? "");
  expect(missing(ids)).toEqual([]);
  expect<unknown>(cases(ids).map(shape)).toEqual(
    expected.map(([id, seed, writer, producer]) => ({
      id,
      line: 5,
      orders: writer === "api" ? API_ORDERS : PAGE_ORDERS,
      seed,
      steps: [
        { adds: [], deletes: [], producers: [producer], writer },
        { adds: ["KEPT"], deletes: [], producers: ["keyboard-type"], writer: "B" },
      ],
    }))
  );
  expect(byId.get("K-markdown-replace")?.uses).toEqual(["witness-K-ordered"]);
});

test("line 6: each writer alone for each sequence of lines 1 to 5, and a whole-container delete for each shape", () => {
  const ids = [
    ...KINDS.flatMap((kind) =>
      BLOCKS.flatMap((block) =>
        PLACES.flatMap((place) =>
          ["A-alone", "B-alone"].map((control) => `control:L-${kind}-${block}-${place}:${control}`)
        )
      )
    ),
    ...BLOCKS.flatMap((block) =>
      ["delete-item-node", "delete-item-api"].map(
        (control) => `control:L-checked-${block}-only:${control}`
      )
    ),
    ...witnessCases
      .filter((entry) => entry.line > 1)
      .flatMap((entry) => entry.steps.map((step) => `control:${entry.id}:${step.writer}-alone`)),
    ...KINDS.flatMap((kind) =>
      ["delete-item-node", "delete-item-api"].map(
        (control) => `control:A-${kind}-delete-p2:${control}`
      )
    ),
    "control:T-menu-delete-type:delete-table",
    "control:C-enter:delete-table",
    "control:K-tab:delete-list-whole",
    "control:K-shift-tab:delete-list-whole",
  ];
  expect(missing(ids)).toEqual([]);
  for (const id of ids) {
    const control = byId.get(id);
    const of = control?.control?.of;
    const original = byId.get(of ?? "");
    const actual = { id, line: control?.line, seed: control?.seed, steps: control?.steps.length };
    expect(actual).toEqual({ id, line: 6, seed: original?.seed, steps: 1 });
  }
  const whole = byId.get("control:L-checked-heading-only:delete-item-node")?.steps[0]?.deletes;
  expect(whole).toEqual({
    boxes: [{ checked: true, words: ["ALPHA", "BRAVO", "CHARLIE", "DELTA"] }],
    marks: [{ mark: "strong", word: "DELTA" }],
    words: ["ALPHA", "BRAVO", "CHARLIE", "DELTA"],
  });
});

test("every case names a seed of the corpus, which holds the words, marks and box states its case names", () => {
  const named = [
    ...everyCase.map((entry) => ({ fixture: entry.fixture, id: entry.id, seed: entry.seed })),
    ...realStackControls.map((entry) => ({ ...entry, id: `control:${entry.id}` })),
  ];
  for (const { fixture: expectation, id, seed } of named) {
    expect({ id, seed: expectationOf(fixture(seed).pm_json) }).toEqual({ id, seed: expectation });
  }
  for (const entry of everyCase) {
    for (const used of entry.uses) {
      expect({ id: entry.id, used: expectationOf(fixture(used).pm_json).words }).toEqual({
        id: entry.id,
        used: entry.fixture.words,
      });
    }
    for (const step of entry.steps) {
      const strays = step.deletes.words.filter((word) => !entry.fixture.words.includes(word));
      expect({ id: entry.id, strays, writer: step.writer }).toEqual({
        id: entry.id,
        strays: [],
        writer: step.writer,
      });
    }
  }
});

test("every producer targets its step's edit, with API fallback confined to whole-table controls", () => {
  for (const entry of everyCase) {
    for (const step of entry.steps) {
      expect(step.producers.length, `${entry.id} ${step.writer}`).toBeGreaterThan(0);
      for (const name of step.producers) {
        const producer: ProducerSpec = producers[name];
        expect(producer.makes, `${entry.id} ${name}`).toContain(step.edit.kind);
        if (step.edit.kind !== "table-removed") {
          expect(producer.by, `${entry.id} ${name}`).toBe(step.writer === "api" ? "api" : "page");
        }
      }
    }
  }
  expect(new Set(everyCase.map((entry) => entry.id)).size).toBe(everyCase.length);
});

test("outside witness mode the controls cover exactly one seed shape of each class", () => {
  const wanted: Readonly<Record<WitnessClass, string>> = {
    "api-delete": "witness-L-plain-bullet-list-only",
    "cell-producers": "witness-T-header-delete-type",
    "list-items": "witness-L-checked-bullet-list-only",
    "list-kind-and-tab": "witness-K-bullet",
    tables: "witness-T-header-delete-type",
  };
  expect([...new Set(oneShapeControls.map((entry) => entry.className))].sort()).toEqual(
    (Object.keys(wanted) as WitnessClass[]).sort()
  );
  expect(oneShapeControls).toEqual(
    witnessControls.filter((entry) => entry.seed === wanted[entry.className])
  );
  for (const entry of oneShapeControls) {
    expect(entry.line).toBe(6);
    expect(ordersOf(entry, 1)).toEqual(["alone"]);
    expect(ordersOf(entry, 2)).toEqual(["alone"]);
  }
});

test("outside witness mode two processes run two one-shape controls of each class and one loss-free case of each class that has one", () => {
  const firstWriterAlone = ["A-alone", "api-alone"];
  const wholeContainerDelete = ["delete-item-node", "delete-table", "delete-list-whole"];
  const classes = [...new Set(oneShapeControls.map((entry) => entry.className))];
  expect(twoProcessCiControls).toHaveLength(2 * classes.length);
  for (const className of classes) {
    const ofShape = oneShapeControls.filter((entry) => entry.className === className);
    const firsts = [firstWriterAlone, wholeContainerDelete].map((ids) =>
      ofShape.find((entry) => ids.includes(entry.control?.id ?? ""))
    );
    const picked = twoProcessCiControls.filter((entry) => entry.className === className);
    expect({ className, ids: picked.map((entry) => entry.id) }).toEqual({
      className,
      ids: firsts.map((entry) => entry?.id ?? "no such control"),
    });
  }

  expect(twoProcessCiCases.map((run) => [run.case.id, run.order])).toEqual([
    ["C-enter", "a-first"],
    ["A-plain-type-p2", "api-while-held"],
    ["T-drag-empty-type", "a-first"],
    ["L-plain-ordered-list-only", "a-first"],
  ]);
  const lossFree = witnessCases.filter((entry) => !knownLoss.has(entry.id));
  expect(twoProcessCiCases.map((run) => run.case.className).sort()).toEqual(
    [...new Set(lossFree.map((entry) => entry.className))].sort()
  );
  for (const run of twoProcessCiCases) {
    const id = run.case.id;
    const actual = {
      expected: run.case.expected,
      id,
      inTable: byId.get(id) === run.case,
      known: knownLoss.has(id),
      order: ordersOf(run.case, 2).includes(run.order),
    };
    expect(actual).toEqual({ expected: "no loss", id, inTable: true, known: false, order: true });
  }
});

test("real-stack control words are new and pairwise distinct, so seed sync cannot satisfy them", () => {
  for (const control of realStackControls) {
    expect(control.typed.map((entry) => entry.writer)).toEqual(["A", "B"]);
    const added = [
      ...control.typed.map((entry) => entry.word),
      ...(control.agent ? [control.agent] : []),
    ];
    const words = [...control.fixture.words, ...added];
    for (const word of added) {
      expect(control.fixture.words).not.toContain(word);
      expect(words.filter((other) => other.includes(word))).toEqual([word]);
    }
    for (const typed of control.typed) expect(control.fixture.words).toContain(typed.after);
  }
});
