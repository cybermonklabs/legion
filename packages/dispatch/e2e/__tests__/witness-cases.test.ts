import { expect, test } from "bun:test";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import {
  oneProcessCiRuns,
  oneProcessCiScenarios,
  oneShapeControls,
  ordersOf,
  type ProducerSpec,
  producers,
  realStackControls,
  reportCiRuns,
  reportRuns,
  twoProcessCiCases,
  twoProcessCiControls,
  type WitnessCase,
  type WitnessClass,
  witnessCases,
  witnessControls,
} from "../witness/cases";
import { mainResults } from "../witness/expectations";
import { expectationOf, expected, netChange } from "../witness/judge";
import { knownLoss } from "../witness/known-losses";
import { placementOf } from "../witness/placement";
import { docOf, treeOf } from "../witness/shadow";

// The witness's case table (e2e/witness/cases.ts) against the plan's "Witness cases", one row for
// each of its six lines: the ids each line names are written out here, from the line's own words,
// and each row fails naming every id the table holds no case for, and every case of the line whose
// seed, steps, producers or orders differ from what the line says. The last rows hold each content
// case and control to no loss, distinguish the schema-impossible request, tie each seed read
// from the corpus's fixture table to the words, marks and box states its case names, and hold
// each case whose step replaces the block a word is typed in to a placement in every order it
// runs (e2e/witness/placement.ts) instead of a known loss.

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
      id: "T-drag-empty-type",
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
    {
      id: "T-repair-promote-type",
      orders: PAGE_ORDERS,
      steps: [
        { adds: [], deletes: header, producers: ["programmatic-header-row-delete"], writer: "A" },
        kept,
      ],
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
  ] as const;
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
      orders:
        id === "K-tab"
          ? { one: [...PAGE_ORDERS.one, "b-offline"], two: [...PAGE_ORDERS.two, "b-offline"] }
          : writer === "api"
            ? API_ORDERS
            : PAGE_ORDERS,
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
      .filter((entry) => entry.line > 1 && entry.noMarkerLimit === undefined)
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
  // A limit beside the previous release runs only where b serves that release, where no control
  // runs (`concurrent-witness.multiprocess.e2e.ts`); its sequence is a case's of its line, whose
  // writers' controls are among those above.
  for (const limit of witnessCases.filter((entry) => entry.noMarkerLimit !== undefined)) {
    const same = witnessCases.find(
      (entry) =>
        entry.noMarkerLimit === undefined &&
        entry.line === limit.line &&
        entry.seed === limit.seed &&
        JSON.stringify(entry.steps) === JSON.stringify(limit.steps)
    );
    expect({ id: limit.id, same: same?.id }).toEqual({ id: limit.id, same: "K-tab-delete-word" });
  }
});

test("only the two-paragraph request and its writer-alone controls expect a schema result", () => {
  expect(
    everyCase
      .filter((entry) => entry.expected !== "no loss")
      .map((entry) => entry.id)
      .sort()
  ).toEqual(["C-programmatic", "control:C-programmatic:A-alone", "control:C-programmatic:B-alone"]);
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
      const original = entry.control === undefined ? entry : byId.get(entry.control.of);
      const writer = original?.steps.find(
        (step) => step.edit.kind === "document-replaced" && step.edit.with.includes(used)
      );
      if (writer === undefined) throw new Error(`${entry.id} names no step that writes ${used}`);
      const wanted = expected(entry.fixture, [writer.deletes], writer.adds);
      const words = [...expectationOf(fixture(used).pm_json).words].sort();
      expect({ id: entry.id, used: words }).toEqual({
        id: entry.id,
        used: [...wanted.words].sort(),
      });
    }
    const steps = [...(entry.before ?? []), ...entry.steps, ...(entry.after ?? [])];
    const known = [...entry.fixture.words, ...steps.flatMap((step) => step.adds)];
    for (const step of steps) {
      const strays = step.deletes.words.filter((word) => !known.includes(word));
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
    for (const step of [...(entry.before ?? []), ...entry.steps, ...(entry.after ?? [])]) {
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

test("the header drag empties cells, while the table menu removes a row with no transaction fallback", () => {
  const drag = byId.get("T-drag-empty-type")?.steps[0];
  expect(drag?.edit).toEqual({ from: "H1", kind: "cells-cut", to: "H2" });
  expect(drag?.producers).toEqual(["drag-across-cells-backspace"]);
  const menu = byId.get("T-menu-delete-type")?.steps[0];
  expect(menu?.edit).toEqual({ kind: "row-removed", text: "H1" });
  expect(menu?.producers).toEqual(["table-menu-delete-row", "mod-slash-delete-row"]);
  expect(byId.get("control:T-menu-delete-type:delete-table")?.steps[0]?.producers).toEqual([
    "table-node-selection-delete",
    "api-block-delete",
  ]);
});

test("the drag's step puts Intro in a new cell before B1's cell, never into B1's cell or a two-paragraph cell", () => {
  const drag = byId.get("C-drag")?.steps[0];
  expect(drag?.edit).toEqual({ cell: "B1", kind: "dragged-to-new-cell", text: "Intro" });
  expect(drag?.producers).toEqual(["text-drag"]);
  expect(drag?.does).toContain("for a new cell immediately before B1's cell");
  expect(drag?.does).toContain("B1 stays unchanged in its own cell");
  expect(drag?.does).toContain("table repair appends an empty cell to every other row");
  expect(drag?.does).not.toContain("into the cell");
  expect(byId.get("C-drag")?.expected).toBe("no loss");
  expect(byId.get("control:C-drag:A-alone")?.steps[0]).toBe(drag);
});

test("outside witness mode the controls cover exactly one seed shape of each class", () => {
  const wanted: Readonly<Partial<Record<WitnessClass, string>>> = {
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
    witnessControls.filter(
      (entry) =>
        entry.seed === wanted[entry.className] && !SCENARIOS.includes(entry.control?.of ?? "")
    )
  );
  for (const entry of oneShapeControls) {
    expect(entry.line).toBe(6);
    expect(ordersOf(entry, 1)).toEqual(["alone"]);
    expect(ordersOf(entry, 2)).toEqual(["alone"]);
  }
});

test("outside witness mode two processes keep two one-shape controls and a loss-free case of each class, with representative fixes across the relay", () => {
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

  const lossFree = witnessCases.filter((entry) => !knownLoss.has(entry.id));
  expect([...new Set(twoProcessCiCases.map((run) => run.case.className))].sort()).toEqual(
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
    const first = twoProcessCiCases.find((each) => each.case.className === run.case.className);
    if (run !== first) {
      const baseline = mainResults.get(`${run.case.id} ${run.order} 2`);
      expect(baseline, `${id} ${run.order} has a measured two-process regression`).toBeDefined();
      expect((baseline?.lost.length ?? 0) > 0 || baseline?.doubled === true).toBe(true);
    }
  }
});

test("outside witness mode one process keeps every original case and order, then a bounded selection of variants", () => {
  const original = witnessCases.filter(({ id }) => !SCENARIOS.includes(id));
  const runs = original.flatMap((entry) =>
    ordersOf(entry, 1).map((order) => ({ case: entry, order }))
  );
  expect(oneProcessCiRuns.slice(0, runs.length)).toEqual(runs);
  expect(oneProcessCiRuns.slice(runs.length)).toEqual([...oneProcessCiScenarios]);
  expect(oneProcessCiScenarios.length).toBeGreaterThan(0);
  expect(oneProcessCiScenarios.length).toBeLessThan(SCENARIOS.length);
  for (const run of oneProcessCiScenarios) {
    expect(SCENARIOS).toContain(run.case.id);
    expect(ordersOf(run.case, 1)).toContain(run.order);
    expect(knownLoss.has(run.case.id)).toBe(false);
  }
});

test("report runs use corpus seeds, supported producers and exact placements, outside the generic loss rows", () => {
  for (const run of reportRuns) {
    const entry = run.case;
    expect(entry.fixture, entry.id).toEqual(expectationOf(fixture(entry.seed).pm_json));
    expect(ordersOf(entry, 2), entry.id).toContain(run.order);
    expect(entry.placement?.[run.order], entry.id).toBeDefined();
    for (const step of [...(entry.before ?? []), ...entry.steps, ...(entry.after ?? [])]) {
      for (const name of step.producers) {
        expect<readonly string[]>(producers[name].makes).toContain(step.edit.kind);
      }
    }
    if (run.report === undefined) {
      expect(witnessCases).toContain(entry);
    } else {
      expect(witnessCases).not.toContain(entry);
      expect(run.report.writer).toBe("B");
      expect(run.report.element.length).toBeGreaterThan(0);
      if (run.report.case === "alignment-fallback") {
        expect(run.report.lengths).toEqual([1_000, 2_001]);
      }
    }
  }
  expect(reportCiRuns.length).toBeGreaterThan(0);
  expect(reportCiRuns.length).toBeLessThan(reportRuns.length);
  for (const run of reportCiRuns) expect(reportRuns).toContain(run);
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

test("known losses name measured cases and link their baseline record; controls are never fixme", () => {
  for (const [id, link] of knownLoss) {
    expect(
      witnessCases.some((entry) => entry.id === id),
      id
    ).toBe(true);
    expect(link.startsWith("dispatch://") || link.startsWith("https://"), id).toBe(true);
    expect(witnessCases.find((entry) => entry.id === id)?.expected).toBe("no loss");
  }
});

/** The cases whose step replaces the block a word is typed in: a header-row delete, the
 *  promotion table repair makes, a Tab, a Shift-Tab, a list's retype and a Markdown replace. */
const STRUCTURAL = [
  "T-api-delete-row",
  "T-menu-delete-type",
  "T-repair-promote-type",
  "T-two-header-deletes",
  "K-tab",
  "K-shift-tab",
  "K-set-markup",
  "K-markdown-replace",
];

test("each case that replaces a typed word's block names a placement in every order it runs and is no known loss; each writer alone names one too", () => {
  expect(missing(STRUCTURAL)).toEqual([]);
  for (const entry of cases(STRUCTURAL)) {
    const orders = [...new Set([...ordersOf(entry, 1), ...ordersOf(entry, 2)])].sort();
    const placed = Object.keys(entry.placement ?? {}).sort();
    const known = knownLoss.has(entry.id);
    expect({ id: entry.id, known, placed }).toEqual({ id: entry.id, known: false, placed: orders });
    for (const step of entry.steps) {
      const id = `control:${entry.id}:${step.writer}-alone`;
      const alone = Object.keys(byId.get(id)?.placement ?? {});
      expect({ alone, id }).toEqual({ alone: ["alone"], id });
    }
  }
});

test("a placement stands only in an order its case runs in, and names the words its fixture replace deliberately drops", () => {
  const deleting: string[] = [];
  for (const entry of everyCase) {
    const orders = [...ordersOf(entry, 1), ...ordersOf(entry, 2)];
    for (const [order, placement] of Object.entries(entry.placement ?? {})) {
      const runs = orders.some((each) => each === order);
      expect({ id: entry.id, order, runs }).toEqual({ id: entry.id, order, runs: true });
      const deleted = placement?.deleted ?? [];
      if (deleted.length > 0) deleting.push(`${entry.id} ${order}: ${deleted.join(" ")}`);
    }
  }
  expect(deleting).toEqual([
    "K-markdown-replace-delete-item api-while-held: KEPT",
    "K-markdown-replace-delete-item page-before-api: KEPT",
    "K-markdown-replace-rewrite api-while-held: KEPT",
    "K-markdown-replace-rewrite page-before-api: KEPT",
  ]);
});

test("every placement names a target its own table or list holds, and words that make up that target's text", () => {
  for (const entry of everyCase) {
    for (const [order, placement] of Object.entries(entry.placement ?? {})) {
      if (placement === undefined) continue;
      const tree = fixture(entry.seed).pm_json;
      expect(() => placementOf(tree, placement), `${entry.id} ${order}`).not.toThrow();
    }
  }
});

test("a list step alone holds the corpus tree it makes, as a page parses it and as storage reads it", () => {
  const made = [
    ["control:K-tab:A-alone", "witness-K-nested"],
    ["control:K-shift-tab:A-alone", "witness-K-bullet"],
    ["control:K-set-markup:A-alone", "witness-K-ordered"],
    ["control:K-markdown-replace:api-alone", "witness-K-bullet"],
  ] as const;
  for (const [id, seed] of made) {
    const placement = byId.get(id)?.placement?.alone;
    if (placement === undefined) throw new Error(`${id} names no placement alone`);
    const entry = fixture(seed);
    const update = new Uint8Array(Buffer.from(entry.yjs_update_v1_b64, "base64"));
    const read = {
      id,
      page: placementOf(entry.pm_json, placement),
      stored: placementOf(treeOf(docOf([update])), placement),
    };
    expect(read).toEqual({ id, page: [], stored: [] });
  }
});

/** The new scenarios as the structural and ordinary checks name them, not computed from the table
 *  under test: dropping a case drops a requested variant, not its assertion. */
const SCENARIOS = [
  "T-menu-delete-type-strong",
  "T-api-delete-row-strong",
  "T-two-header-deletes-api",
  "T-menu-delete-last-row",
  "T-api-delete-last-row",
  "T-menu-delete-cut",
  "T-api-delete-cut",
  "K-tab-strong",
  "K-shift-tab-strong",
  "K-markdown-markers-strong",
  "K-tab-checked",
  "K-shift-tab-checked",
  "K-markdown-markers-checked",
  "K-tab-unchecked",
  "K-shift-tab-unchecked",
  "K-markdown-markers-unchecked",
  "K-markdown-markers",
  "K-markdown-replace-delete-item",
  "K-markdown-replace-rewrite",
  "K-tab-delete-word",
  "K-tab-delete-item",
  "K-tab-toggle",
  "K-api-move-delete-word",
  "K-api-move-delete-item",
  "K-api-move-toggle",
  "K-markdown-markers-delete-word",
  "K-markdown-markers-delete-item",
  "K-markdown-markers-toggle",
  "K-list-order-delete-word",
  "K-list-order-delete-item",
  "K-list-order-toggle",
  "K-tab-undo",
  "K-tab-redo",
  "K-undo-delete-tab",
  "K-redo-delete-tab",
  "K-undo-delete-drag",
  "K-redo-delete-drag",
  "K-undo-delete-retype",
  "K-redo-delete-retype",
  "K-drag",
  "K-move-up",
  "K-move-down",
  "K-api-move",
  "K-drag-strong",
  "K-move-up-strong",
  "K-move-down-strong",
  "K-api-move-strong",
  "K-list-order",
  "K-list-order-strong",
  "K-set-markup-strong",
  "K-markdown-replace-strong",
  "K-api-move-nested",
  "K-api-move-nested-strong",
  "K-api-move-paragraph",
  "K-tab-api-word",
  "K-api-move-list",
  "K-api-move-list-adjacent",
  "K-api-move-list-delete-second",
  "K-api-move-list-delete-third",
  "K-api-move-list-delete-word",
  "K-delete-last-item",
  "K-api-delete-last-item",
];

test("every case and control holds at most one held step for each writer, the one step a run prepares for it", () => {
  const doubled = [...witnessCases, ...witnessControls].flatMap((entry) => {
    const writers = entry.steps.map(({ writer }) => writer);
    return writers.length === new Set(writers).size ? [] : [entry.id];
  });
  expect(doubled).toEqual([]);
});

test("every new scenario has its corpus seed's expectation, a placement in every order on one process and two, no known loss and each writer's control alone", () => {
  expect(missing(SCENARIOS)).toEqual([]);
  for (const entry of cases(SCENARIOS)) {
    expect(entry.fixture, entry.id).toEqual(expectationOf(fixture(entry.seed).pm_json));
    expect(knownLoss.has(entry.id), entry.id).toBe(false);
    const orders = [...new Set([...ordersOf(entry, 1), ...ordersOf(entry, 2)])].sort();
    expect(Object.keys(entry.placement ?? {}).sort(), entry.id).toEqual(orders);
    const all = [...entry.steps, ...(entry.before ?? []), ...(entry.after ?? [])];
    for (const writer of new Set(all.map((step) => step.writer))) {
      const control = byId.get(`control:${entry.id}:${writer}-alone`);
      expect(control?.steps, entry.id).toEqual(
        entry.steps.filter((step) => step.writer === writer)
      );
      expect(control?.before ?? [], entry.id).toEqual(
        (entry.before ?? []).filter((step) => step.writer === writer)
      );
      expect(control?.after ?? [], entry.id).toEqual(
        (entry.after ?? []).filter((step) => step.writer === writer)
      );
      expect(control?.placement?.alone, entry.id).toBeDefined();
      expect(control?.orders, entry.id).toEqual({
        oneProcess: ["alone"],
        twoProcesses: ["alone"],
      });
    }
  }
});

test("strong-run seeds continue past the typing quote, and the placement keeps every character of KEPT strong", () => {
  for (const id of SCENARIOS.filter((name) => name.endsWith("-strong"))) {
    const entry = byId.get(id);
    if (entry === undefined) throw new Error(`no case ${id}`);
    const edit = entry.steps.find((step) => step.edit.kind === "typed")?.edit;
    if (edit?.kind !== "typed") throw new Error(`${id} has no typing step`);
    const text = expectationOf(fixture(entry.seed).pm_json);
    expect(text.words.indexOf("STRONGTAIL"), id).toBe(text.words.indexOf(edit.quote) + 1);
    expect(text.marks, id).toContainEqual({ mark: "strong", word: "STRONGTAIL" });
    for (const placement of Object.values(entry.placement ?? {})) {
      expect(placement?.words, id).toContainEqual({ marks: ["strong"], word: "KEPT" });
    }
  }
});

test("fixture replaces carry KEPT unless they rewrite or delete item 2", () => {
  for (const id of ["K-markdown-markers", "K-markdown-replace"]) {
    const entry = byId.get(id);
    if (entry === undefined) throw new Error(`no case ${id}`);
    for (const placement of Object.values(entry.placement ?? {})) {
      expect(placement?.deleted, id).toBeUndefined();
      expect(placement?.words, id).toContainEqual({ marks: [], word: "KEPT" });
    }
  }
  for (const id of ["K-markdown-replace-delete-item", "K-markdown-replace-rewrite"]) {
    const entry = byId.get(id);
    if (entry === undefined) throw new Error(`no case ${id}`);
    for (const placement of Object.values(entry.placement ?? {})) {
      expect(placement?.deleted, id).toEqual(["KEPT"]);
      expect(
        placement?.words.some(({ word }) => word === "KEPT"),
        id
      ).toBe(false);
    }
  }
});

test("before and after steps leave the judge net words: one Undo removes KEPT, Redo brings it back once, and the undone item stays until Redo deletes it again", () => {
  for (const [id, kept] of [
    ["K-tab-undo", false],
    ["K-tab-redo", true],
    ["K-undo-delete-tab", true],
    ["K-redo-delete-tab", false],
    ["K-undo-delete-drag", true],
    ["K-redo-delete-drag", false],
    ["K-undo-delete-retype", true],
    ["K-redo-delete-retype", false],
  ] as const) {
    const entry = byId.get(id);
    if (entry === undefined) throw new Error(`no case ${id}`);
    const change = netChange([...(entry.before ?? []), ...entry.steps, ...(entry.after ?? [])]);
    const words = expected(entry.fixture, change.deleted, change.added).words;
    const word = id === "K-tab-undo" || id === "K-tab-redo" ? "KEPT" : "KTARGET";
    expect(
      words.filter((candidate) => candidate === word),
      id
    ).toEqual(kept ? [word] : []);
  }
});
