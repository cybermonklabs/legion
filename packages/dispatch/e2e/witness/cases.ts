/** The witness's case table: one case for each sequence the concurrent-edit witness drives, each
 *  with the corpus seed it starts from, what that seed holds as the judge reads it, each writer's
 *  step, and the orders it runs in on one process and on two.
 *
 *  A seed is a corpus file (`packages/envoy/internal/dispatch/pmdoc/testdata/corpus/<seed>.md`),
 *  loaded through `fixture(<seed>)` of `web/src/__tests__/pmdoc-fixtures.ts`, never Markdown
 *  written here. Each seed opens with `Intro`, the paragraph the planning probes seeded before the
 *  container, so a case that loses the whole container ends as the probes measured it rather than
 *  as an empty document. Cases that share a shape share its seed.
 *
 *  A step names its producers, the gestures that make it, in the order a row tries them
 *  (`e2e/witness/gestures.ts` drives each), what it deletes on purpose and the words it adds. The
 *  judge (`judge.ts`) holds every surface to the seed's words, marks and box states less what the
 *  steps deleted and with what they added. Every case and every control expects no loss: no row
 *  asserts a loss, and a measured loss on `main` is marked in `knownLoss` from its record.
 *
 *  `e2e/__tests__/witness-cases.test.ts` holds this table to the inventory, one line at a time,
 *  and each seed to the words, marks and box states its case names. */

import type { BoxExpectation, Deletion, FixtureExpectation, MarkExpectation } from "./judge";

/** The class a case belongs to, which names the document of `witness-records` it is reported in
 *  (`report.ts`). */
export type WitnessClass =
  | "list-items"
  | "api-delete"
  | "tables"
  | "cell-producers"
  | "list-kind-and-tab";

/** Who makes a step: page A, page B, or an agent's write through the API. */
export type Writer = "A" | "B" | "api";

/** How the frames of a run's writers reach the rooms ("Two-process orders", `run.ts`):
 *
 *  - `a-first`: A's frames reach A's process first, then B's reach B's;
 *  - `b-first`: the same, reversed;
 *  - `both-local`: both applied before either process catches up, under the document's lock;
 *  - `api-while-held`: the API writes on its process while the page holds its frames both ways;
 *  - `page-before-api`: the page's frames apply on its process before the API's write, parked
 *    after its first append, is seen;
 *  - `alone`: one writer, for a control. */
export type OrderId =
  | "a-first"
  | "b-first"
  | "both-local"
  | "api-while-held"
  | "page-before-api"
  | "alone";

/** One writer's step. */
export interface WitnessStep {
  readonly writer: Writer;
  /** What the step does, in a sentence the record carries. */
  readonly does: string;
  /** The producers that make the step, in the order a row tries them; the last is the
   *  programmatic fallback where the case has one. */
  readonly producers: readonly string[];
  readonly deletes: Deletion;
  readonly adds: readonly string[];
}

/** One case, or one control of a case (`control` set). */
export interface WitnessCase {
  readonly id: string;
  readonly className: WitnessClass;
  /** The line of the plan's "Witness cases" the case stands for: 1 to 5 for a case, 6 for a
   *  negative control. */
  readonly line: 1 | 2 | 3 | 4 | 5 | 6;
  /** The corpus fixture the run seeds. */
  readonly seed: string;
  /** Other corpus fixtures a step writes, such as a replacement's Markdown. */
  readonly uses: readonly string[];
  /** For a control: the case it controls and its own id, `witness control:<of>:<id>`. */
  readonly control?: { readonly of: string; readonly id: string };
  /** The list block of an item case, which a record document over 1 MiB is split by. */
  readonly block?: ListBlock;
  readonly fixture: FixtureExpectation;
  readonly steps: readonly WitnessStep[];
  readonly orders: {
    readonly oneProcess: readonly OrderId[];
    readonly twoProcesses: readonly OrderId[];
  };
  readonly expected: "no loss";
}

/** The kinds of list item: plain, checked and unchecked. */
export const itemKinds = ["plain", "checked", "unchecked"] as const;
export type ItemKind = (typeof itemKinds)[number];

/** The block that follows an item's two paragraphs, `none` for an item of the two alone. */
export const listBlocks = [
  "bullet-list",
  "ordered-list",
  "heading",
  "code",
  "quote",
  "table",
  "rule",
  "callout",
  "none",
] as const;
export type ListBlock = (typeof listBlocks)[number];

/** As the only item, or between `SIBBEFORE` and `SIBAFTER`. */
export const itemPlaces = ["only", "siblings"] as const;
export type ItemPlace = (typeof itemPlaces)[number];

/** The edit the page makes while the API deletes the item's first paragraph. */
export const apiEdits = ["delete-p2", "type-p2", "type-nested"] as const;
export type ApiEdit = (typeof apiEdits)[number];

/** The word a page types into what the other writer changes. */
export const KEPT = "KEPT";

/** The producers of a paragraph's deletion inside an item, in the order a row tries them: a
 *  Ctrl-click on the paragraph's text, which selects its node (prosemirror-view's
 *  `selectClickedNode`), then Delete; the paragraph's text emptied, then Backspace at the start of
 *  the paragraph after it (`joinMaybeClear`); and the planning probe's programmatic `tr.delete`
 *  of the paragraph. */
export const paragraphDeleteProducers = [
  "node-selection-delete",
  "emptied-paragraph-join",
  "programmatic-delete",
] as const;

/** The orders of a run of two pages, and of a run of the API and one page. */
const pageOrders = {
  oneProcess: ["a-first", "b-first"],
  twoProcesses: ["a-first", "b-first", "both-local"],
} as const;
const apiOrders = {
  oneProcess: ["api-while-held", "page-before-api"],
  twoProcesses: ["api-while-held", "page-before-api"],
} as const;
const aloneOrders = { oneProcess: ["alone"], twoProcesses: ["alone"] } as const;

function deleting(words: readonly string[], more: Partial<Deletion> = {}): Deletion {
  return { boxes: more.boxes ?? [], marks: more.marks ?? [], words };
}

const STRONG_DELTA: MarkExpectation = { mark: "strong", word: "DELTA" };

/** The words of an item `[ALPHA, BRAVO, block]`: the block holds `CHARLIE DELTA` but for a rule,
 *  which holds no text, and `none`, the item of its two paragraphs alone. */
function itemWords(block: ListBlock): string[] {
  return block === "rule" || block === "none"
    ? ["ALPHA", "BRAVO"]
    : ["ALPHA", "BRAVO", "CHARLIE", "DELTA"];
}

/** The marks of an item's block: `DELTA` is strong in every block that holds text but a code
 *  block, which carries no mark. */
function itemMarks(block: ListBlock): MarkExpectation[] {
  return block === "rule" || block === "none" || block === "code" ? [] : [STRONG_DELTA];
}

function itemBoxes(kind: ItemKind, block: ListBlock): BoxExpectation[] {
  return kind === "plain" ? [] : [{ checked: kind === "checked", words: itemWords(block) }];
}

/** What the seed `witness-L-<kind>-<block>-<place>` holds. */
function itemFixture(kind: ItemKind, block: ListBlock, place: ItemPlace): FixtureExpectation {
  const siblings = place === "siblings";
  return {
    boxes: itemBoxes(kind, block),
    marks: itemMarks(block),
    words: [
      "Intro",
      ...(siblings ? ["SIBBEFORE"] : []),
      ...itemWords(block),
      ...(siblings ? ["SIBAFTER"] : []),
    ],
  };
}

/** The deletion of the whole item: its words, its marks and its box. */
function wholeItem(kind: ItemKind, block: ListBlock): Deletion {
  return { boxes: itemBoxes(kind, block), marks: itemMarks(block), words: itemWords(block) };
}

const deleteAlpha: WitnessStep = {
  adds: [],
  deletes: deleting(["ALPHA"]),
  does: "deletes the item's first paragraph, ALPHA",
  producers: paragraphDeleteProducers,
  writer: "A",
};

const deleteBravo: WitnessStep = {
  adds: [],
  deletes: deleting(["BRAVO"]),
  does: "deletes the item's second paragraph, BRAVO",
  producers: paragraphDeleteProducers,
  writer: "B",
};

const listItemCases: WitnessCase[] = itemKinds.flatMap((kind) =>
  listBlocks.flatMap((block) =>
    itemPlaces.map((place): WitnessCase => {
      const id = `L-${kind}-${block}-${place}`;
      return {
        block,
        className: "list-items",
        expected: "no loss",
        fixture: itemFixture(kind, block, place),
        id,
        line: 1,
        orders: pageOrders,
        seed: `witness-${id}`,
        steps: [deleteAlpha, deleteBravo],
        uses: [],
      };
    })
  )
);

const apiDeleteAlpha: WitnessStep = {
  adds: [],
  deletes: deleting(["ALPHA"]),
  does: 'deletes the item\'s first paragraph, ALPHA, by its block id ({"op":"delete","block":…}) as an agent',
  producers: ["api-block-delete"],
  writer: "api",
};

const apiEditSteps: Record<ApiEdit, WitnessStep> = {
  "delete-p2": deleteBravo,
  "type-nested": {
    adds: [KEPT],
    deletes: deleting([]),
    does: `types ${KEPT} at the end of the nested list's item, CHARLIE DELTA`,
    producers: ["keyboard-type"],
    writer: "B",
  },
  "type-p2": {
    adds: [KEPT],
    deletes: deleting([]),
    does: `types ${KEPT} at the end of the item's second paragraph, BRAVO`,
    producers: ["keyboard-type"],
    writer: "B",
  },
};

const apiDeleteCases: WitnessCase[] = itemKinds.flatMap((kind) =>
  apiEdits.map(
    (edit): WitnessCase => ({
      block: "bullet-list",
      className: "api-delete",
      expected: "no loss",
      fixture: itemFixture(kind, "bullet-list", "only"),
      id: `A-${kind}-${edit}`,
      line: 2,
      orders: apiOrders,
      seed: `witness-L-${kind}-bullet-list-only`,
      steps: [apiDeleteAlpha, apiEditSteps[edit]],
      uses: [],
    })
  )
);

/** The table seed `| H1 | H2 |`, `| **A1** | A2 |`, `| B1 | B2 |` after `Intro`. */
const TABLE_SEED = "witness-T-header-delete-type";

const tableFixture: FixtureExpectation = {
  boxes: [],
  marks: [{ mark: "strong", word: "A1" }],
  words: ["Intro", "H1", "H2", "A1", "A2", "B1", "B2"],
};

const headerRow = deleting(["H1", "H2"]);

const headerMenuDelete = (writer: Writer): WitnessStep => ({
  adds: [],
  deletes: headerRow,
  does: "deletes the header row through the table menu (Edit table, or Mod-/, then Delete row) with the caret in H1",
  producers: ["table-menu-delete-row", "mod-slash-delete-row"],
  writer,
});

const typeKeptInFirstBodyCell: WitnessStep = {
  adds: [KEPT],
  deletes: deleting([]),
  does: `types ${KEPT} at the start of the first body cell, **A1**`,
  producers: ["keyboard-type"],
  writer: "B",
};

/** One table case. `T-api-delete-row`'s row 0 is the header row, the index `delete_row` takes
 *  for it (`pmdoc.DeleteTableRow`), and the page types into the first body cell, which that
 *  delete promotes into the header as the table menu's does. */
function tableCase(id: string, steps: readonly WitnessStep[], api: boolean): WitnessCase {
  return {
    className: "tables",
    expected: "no loss",
    fixture: tableFixture,
    id,
    line: 3,
    orders: api ? apiOrders : pageOrders,
    seed: TABLE_SEED,
    steps,
    uses: [],
  };
}

const tableCases: WitnessCase[] = [
  tableCase("T-menu-delete-type", [headerMenuDelete("A"), typeKeptInFirstBodyCell], false),
  tableCase("T-two-header-deletes", [headerMenuDelete("A"), headerMenuDelete("B")], false),
  tableCase(
    "T-drag-delete-type",
    [
      {
        adds: [],
        deletes: headerRow,
        does: "drags across every header cell, then presses Backspace (dragAcrossCells, the table keyboard plugin's row delete)",
        producers: ["drag-across-cells-backspace"],
        writer: "A",
      },
      typeKeptInFirstBodyCell,
    ],
    false
  ),
  tableCase(
    "T-api-delete-row",
    [
      {
        adds: [],
        deletes: headerRow,
        does: 'deletes row 0, the header row, with {"op":"delete_row","index":0} as an agent',
        producers: ["api-delete-row"],
        writer: "api",
      },
      typeKeptInFirstBodyCell,
    ],
    true
  ),
];

/** The cell every cell producer acts in, and the page beside it types `KEPT` in. */
const CELL = "B1";

const typeKeptInCell: WitnessStep = {
  adds: [KEPT],
  deletes: deleting([]),
  does: `types ${KEPT} at the start of the cell ${CELL}`,
  producers: ["keyboard-type"],
  writer: "B",
};

/** The cell producers, each once on one process and once on two, in the order a cell that holds
 *  other than one paragraph is tried for; the transaction last is the programmatic fallback. */
const cellSteps: readonly (readonly [string, WitnessStep])[] = [
  [
    "C-enter",
    {
      adds: [],
      deletes: deleting([]),
      does: `presses Enter at the end of the cell ${CELL}'s text`,
      producers: ["keyboard-enter"],
      writer: "A",
    },
  ],
  [
    "C-paste",
    {
      adds: ["PASTEONE", "PASTETWO"],
      deletes: deleting([]),
      does: `pastes two paragraphs, PASTEONE and PASTETWO, at the end of the cell ${CELL}'s text (paste(), e2e/editor.ts)`,
      producers: ["clipboard-paste"],
      writer: "A",
    },
  ],
  [
    "C-cut-within",
    {
      adds: [],
      deletes: deleting([CELL]),
      does: `selects the text ${CELL} within its cell and cuts it`,
      producers: ["keyboard-cut"],
      writer: "A",
    },
  ],
  [
    "C-cut-selection",
    {
      adds: [],
      deletes: deleting([CELL, "B2"]),
      does: `cuts a cell selection over the cells ${CELL} and B2`,
      producers: ["cell-selection-cut"],
      writer: "A",
    },
  ],
  [
    "C-drag",
    {
      adds: [],
      deletes: deleting([]),
      does: `drags the selected text of the paragraph Intro into the cell ${CELL}`,
      producers: ["text-drag"],
      writer: "A",
    },
  ],
  [
    "C-api-insert",
    {
      adds: ["INSERTED"],
      deletes: deleting([]),
      does: `inserts a paragraph, INSERTED, anchored after the cell ${CELL}'s paragraph, as an agent`,
      producers: ["api-anchored-insert"],
      writer: "api",
    },
  ],
  [
    "C-programmatic",
    {
      adds: [],
      deletes: deleting([]),
      does: `dispatches a transaction that makes the cell ${CELL} hold two paragraphs`,
      producers: ["programmatic-two-paragraphs"],
      writer: "A",
    },
  ],
];

const cellCases: WitnessCase[] = cellSteps.map(
  ([id, step]): WitnessCase => ({
    className: "cell-producers",
    expected: "no loss",
    fixture: tableFixture,
    id,
    line: 4,
    orders:
      step.writer === "api"
        ? { oneProcess: ["api-while-held"], twoProcesses: ["api-while-held"] }
        : { oneProcess: ["a-first"], twoProcesses: ["a-first"] },
    seed: TABLE_SEED,
    steps: [step, typeKeptInCell],
    uses: [],
  })
);

const listFixture: FixtureExpectation = {
  boxes: [],
  marks: [],
  words: ["Intro", "KFIRST", "KTARGET", "KLAST"],
};

const typeKeptInTarget: WitnessStep = {
  adds: [KEPT],
  deletes: deleting([]),
  does: `types ${KEPT} at the end of item 2, KTARGET`,
  producers: ["keyboard-type"],
  writer: "B",
};

function listCase(
  id: string,
  seed: string,
  step: WitnessStep,
  uses: readonly string[] = []
): WitnessCase {
  return {
    className: "list-kind-and-tab",
    expected: "no loss",
    fixture: listFixture,
    id,
    line: 5,
    orders: step.writer === "api" ? apiOrders : pageOrders,
    seed,
    steps: [step, typeKeptInTarget],
    uses,
  };
}

const listKindCases: WitnessCase[] = [
  listCase(
    "K-markdown-replace",
    "witness-K-bullet",
    {
      adds: [],
      deletes: deleting([]),
      does: "replaces the whole document with the ordered list (witness-K-ordered), then with the bullet list again (witness-K-bullet), as an agent",
      producers: ["api-markdown-replace"],
      writer: "api",
    },
    ["witness-K-ordered"]
  ),
  listCase("K-set-markup", "witness-K-bullet", {
    adds: [],
    deletes: deleting([]),
    does: "changes the list to an ordered list with a programmatic setNodeMarkup, since no command changes a list's type in place",
    producers: ["programmatic-set-node-markup"],
    writer: "A",
  }),
  listCase("K-tab", "witness-K-bullet", {
    adds: [],
    deletes: deleting([]),
    does: "presses Tab in item 2, KTARGET (list-tab.ts)",
    producers: ["keyboard-tab"],
    writer: "A",
  }),
  listCase("K-shift-tab", "witness-K-nested", {
    adds: [],
    deletes: deleting([]),
    does: "presses Shift-Tab in the nested item, KTARGET",
    producers: ["keyboard-shift-tab"],
    writer: "A",
  }),
];

/** The cases of lines 1 to 5. */
export const witnessCases: readonly WitnessCase[] = [
  ...listItemCases,
  ...apiDeleteCases,
  ...tableCases,
  ...cellCases,
  ...listKindCases,
];

function control(of: WitnessCase, id: string, steps: readonly WitnessStep[]): WitnessCase {
  return {
    ...of,
    control: { id, of: of.id },
    id: `control:${of.id}:${id}`,
    line: 6,
    orders: aloneOrders,
    steps,
  };
}

/** Each writer of `of` alone, with the producer its case selected. */
function aloneControls(of: WitnessCase): WitnessCase[] {
  return of.steps.map((step) => control(of, `${step.writer}-alone`, [step]));
}

function caseNamed(id: string): WitnessCase {
  const found = witnessCases.find((candidate) => candidate.id === id);
  if (found === undefined) throw new Error(`the case table holds no case ${id}`);
  return found;
}

/** The item deletes of an item shape: by node selection and Delete, and by the API's delete of
 *  its block. */
function itemDeleteControls(of: WitnessCase, kind: ItemKind, block: ListBlock): WitnessCase[] {
  const whole = wholeItem(kind, block);
  return [
    control(of, "delete-item-node", [
      {
        adds: [],
        deletes: whole,
        does: "selects the whole item as a node and presses Delete",
        producers: ["item-node-selection-delete"],
        writer: "A",
      },
    ]),
    control(of, "delete-item-api", [
      {
        adds: [],
        deletes: whole,
        does: "deletes the item's block by its id as an agent",
        producers: ["api-block-delete"],
        writer: "api",
      },
    ]),
  ];
}

const deleteWholeTable: WitnessStep = {
  adds: [],
  deletes: { boxes: [], marks: tableFixture.marks, words: tableFixture.words.slice(1) },
  does: "deletes the whole table through the table menu",
  producers: ["table-menu-delete-table"],
  writer: "A",
};

const deleteWholeList: WitnessStep = {
  adds: [],
  deletes: deleting(listFixture.words.slice(1)),
  does: "selects the whole list and presses Delete",
  producers: ["list-selection-delete"],
  writer: "A",
};

/** The negative controls of line 6, for each shape of lines 1 to 5: each writer alone, and a
 *  deliberate delete of the whole container the case edits. A list item's shape is each block
 *  type as a checked item alone, and each kind of the item before a bullet list the API deletes
 *  from; the table's is the seed both the table and the cell cases share; a list's is the bullet
 *  list and the nested list. */
export const witnessControls: readonly WitnessCase[] = [
  ...listBlocks.flatMap((block) => {
    const shape = caseNamed(`L-checked-${block}-only`);
    return [...aloneControls(shape), ...itemDeleteControls(shape, "checked", block)];
  }),
  ...apiDeleteCases.flatMap(aloneControls),
  ...itemKinds.flatMap((kind) =>
    itemDeleteControls(caseNamed(`A-${kind}-delete-p2`), kind, "bullet-list")
  ),
  ...tableCases.flatMap(aloneControls),
  control(caseNamed("T-menu-delete-type"), "delete-table-menu", [deleteWholeTable]),
  ...cellCases.flatMap(aloneControls),
  control(caseNamed("C-enter"), "delete-table-menu", [deleteWholeTable]),
  ...listKindCases.flatMap(aloneControls),
  control(caseNamed("K-tab"), "delete-list-whole", [deleteWholeList]),
  control(caseNamed("K-shift-tab"), "delete-list-whole", [deleteWholeList]),
];

/** The two real-stack controls every witness collection runs first (`witness control:observer`
 *  and `witness control:store-gate`), each with its own seed: the raw observers receive the
 *  words the editor types, and the document lock holds storage at the seed while rooms apply. */
export const realStackControls: readonly {
  readonly id: "observer" | "store-gate";
  readonly seed: string;
  readonly fixture: FixtureExpectation;
}[] = [
  {
    fixture: { boxes: [], marks: [], words: ["Intro", "OBSERVEONE", "OBSERVETWO"] },
    id: "observer",
    seed: "witness-control-observer",
  },
  {
    fixture: { boxes: [], marks: [], words: ["Intro", "GATEONE", "GATETWO"] },
    id: "store-gate",
    seed: "witness-control-store-gate",
  },
];

/** The orders `witnessCase` runs in on `processes` processes. `both-local` needs two rooms. */
export function ordersOf(witnessCase: WitnessCase, processes: 1 | 2): readonly OrderId[] {
  return processes === 1 ? witnessCase.orders.oneProcess : witnessCase.orders.twoProcesses;
}

/** The cases whose record on `main` is a measured loss, each with its record's link; the fix that
 *  keeps a case's content takes it out. Written from the records (`witness-records`), so it is
 *  empty until they exist. */
export const knownLoss: ReadonlyMap<string, string> = new Map();
