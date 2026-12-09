import { expect, test } from "bun:test";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import {
  ordersOf,
  realStackControls,
  type WitnessCase,
  witnessCases,
  witnessControls,
} from "../witness/cases";
import { expectationOf } from "../witness/judge";

// The witness's case table (e2e/witness/cases.ts) against the plan's "Witness cases", one row for
// each of its six lines: the ids each line names are written out here, from the line's own words,
// and each row fails naming every id the table holds no case for, and every case of the line whose
// seed, steps, producers or orders differ from what the line says. The last rows hold every case
// and control to the verdict no loss, and every seed, read from the corpus's fixture table, to the
// words, marks and box states its case names.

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
const PARAGRAPH_PRODUCERS = [
  "node-selection-delete",
  "emptied-paragraph-join",
  "programmatic-delete",
];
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

test("line 1: a case for each list item of each kind, block and place, A deleting ALPHA and B deleting BRAVO", () => {
  const ids = KINDS.flatMap((kind) =>
    BLOCKS.flatMap((block) => PLACES.map((place) => `L-${kind}-${block}-${place}`))
  );
  expect(ids).toHaveLength(54);
  expect(missing(ids)).toEqual([]);
  expect<unknown>(cases(ids).map(shape)).toEqual(
    ids.map((id) => ({
      id,
      line: 1,
      orders: PAGE_ORDERS,
      seed: `witness-${id}`,
      steps: [
        { adds: [], deletes: ["ALPHA"], producers: PARAGRAPH_PRODUCERS, writer: "A" },
        { adds: [], deletes: ["BRAVO"], producers: PARAGRAPH_PRODUCERS, writer: "B" },
      ],
    }))
  );
});

test("line 2: a case for each kind of the item before a bullet list, the API deleting ALPHA beside each edit of the page", () => {
  const edits = {
    "delete-p2": { adds: [], deletes: ["BRAVO"], producers: PARAGRAPH_PRODUCERS, writer: "B" },
    "type-nested": { adds: ["KEPT"], deletes: [], producers: ["keyboard-type"], writer: "B" },
    "type-p2": { adds: ["KEPT"], deletes: [], producers: ["keyboard-type"], writer: "B" },
  };
  const ids = KINDS.flatMap((kind) => Object.keys(edits).map((edit) => `A-${kind}-${edit}`));
  expect(missing(ids)).toEqual([]);
  expect<unknown>(cases(ids).map(shape)).toEqual(
    KINDS.flatMap((kind) =>
      Object.entries(edits).map(([edit, page]) => ({
        id: `A-${kind}-${edit}`,
        line: 2,
        orders: API_ORDERS,
        seed: `witness-L-${kind}-bullet-list-only`,
        steps: [
          { adds: [], deletes: ["ALPHA"], producers: ["api-block-delete"], writer: "api" },
          page,
        ],
      }))
    )
  );
});

test("line 3: a case for each header-row step on the table seed, beside KEPT typed in the first body cell", () => {
  const menu = ["table-menu-delete-row", "mod-slash-delete-row"];
  const header = ["H1", "H2"];
  const kept = { adds: ["KEPT"], deletes: [], producers: ["keyboard-type"], writer: "B" };
  const expected = [
    {
      id: "T-menu-delete-type",
      orders: PAGE_ORDERS,
      steps: [{ adds: [], deletes: header, producers: menu, writer: "A" }, kept],
    },
    {
      id: "T-two-header-deletes",
      orders: PAGE_ORDERS,
      steps: [
        { adds: [], deletes: header, producers: menu, writer: "A" },
        { adds: [], deletes: header, producers: menu, writer: "B" },
      ],
    },
    {
      id: "T-drag-delete-type",
      orders: PAGE_ORDERS,
      steps: [
        { adds: [], deletes: header, producers: ["drag-across-cells-backspace"], writer: "A" },
        kept,
      ],
    },
    {
      id: "T-api-delete-row",
      orders: API_ORDERS,
      steps: [{ adds: [], deletes: header, producers: ["api-delete-row"], writer: "api" }, kept],
    },
  ];
  expect(missing(expected.map(({ id }) => id))).toEqual([]);
  expect<unknown>(cases(expected.map(({ id }) => id)).map(shape)).toEqual(
    expected.map((entry) => ({ ...entry, line: 3, seed: "witness-T-header-delete-type" }))
  );
});

test("line 4: a case for each cell producer, once on one process and once on two, the programmatic fallback last", () => {
  const producers = [
    ["C-enter", "keyboard-enter"],
    ["C-paste", "clipboard-paste"],
    ["C-cut-within", "keyboard-cut"],
    ["C-cut-selection", "cell-selection-cut"],
    ["C-drag", "text-drag"],
    ["C-api-insert", "api-anchored-insert"],
    ["C-programmatic", "programmatic-two-paragraphs"],
  ];
  const ids = producers.map(([id]) => id ?? "");
  expect(missing(ids)).toEqual([]);
  const lineFour = witnessCases.filter((entry) => entry.line === 4).map((entry) => entry.id);
  expect(lineFour).toEqual(ids);
  const kept = { adds: ["KEPT"], deletes: [], producers: ["keyboard-type"], writer: "B" };
  for (const [id, producer] of producers) {
    const entry = byId.get(id ?? "");
    const read = entry === undefined ? undefined : shape(entry);
    expect({ id, producers: read?.steps[0]?.producers }).toEqual({ id, producers: [producer] });
    expect({ id, seed: read?.seed }).toEqual({ id, seed: "witness-T-header-delete-type" });
    expect<unknown>({ id, other: read?.steps[1] }).toEqual({ id, other: kept });
    const runs = { one: read?.orders.one.length, two: read?.orders.two.length };
    expect({ id, runs }).toEqual({ id, runs: { one: 1, two: 1 } });
  }
});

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

test("line 6: each writer alone and a whole-container delete for each shape of lines 1 to 5", () => {
  const ids = [
    ...BLOCKS.flatMap((block) =>
      ["A-alone", "B-alone", "delete-item-node", "delete-item-api"].map(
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
    "control:T-menu-delete-type:delete-table-menu",
    "control:C-enter:delete-table-menu",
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

test("every case and every control expects no loss", () => {
  expect(
    everyCase.filter((entry) => entry.expected !== "no loss").map((entry) => entry.id)
  ).toEqual([]);
  expect(everyCase.length).toBeGreaterThan(witnessCases.length);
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
