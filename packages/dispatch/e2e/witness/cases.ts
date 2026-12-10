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
 *  (`e2e/witness/gestures.ts` drives each), the edit each of them must make, which the writer's
 *  own tree must show before the run takes the producer (`step-edits.ts`), what it deletes on
 *  purpose and the words it adds. The judge (`judge.ts`) holds every surface to the seed's words,
 *  marks and box states less what the steps deleted and with what they added. Content cases and
 *  controls expect no loss: no row asserts a loss, and a measured loss on `main` is marked in
 *  `knownLoss` from its record. The two-paragraph cell request and its writer-alone controls
 *  instead record that the live schema cannot produce the step, with no content-loss conclusion.
 *  The drag onto a cell makes the table-shape change a person's drag makes, a new cell and the
 *  empty cells table repair adds, which its record names apart from the judgement (`record.ts`).
 *
 *  `e2e/__tests__/witness-cases.test.ts` holds this table to the inventory, one line at a time,
 *  and each seed to the words, marks and box states its case names. */

import type { BoxExpectation, Deletion, FixtureExpectation, MarkExpectation } from "./judge";

/** The class a case belongs to; `report.ts` groups records by class and process count. */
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

/** The edit a step makes, which a page writer's own tree must show once a producer ran before the
 *  run takes that producer (`editShown`, `step-edits.ts`), and which names what an agent's write
 *  addresses. Each names its target by text the seed holds once. */
export type StepEdit =
  /** The paragraph whose whole text is `text` gone, and nothing else of the tree changed. */
  | { readonly kind: "paragraph-removed"; readonly text: string }
  /** The list item whose first paragraph reads `text` gone, with every word it held. */
  | { readonly kind: "item-removed"; readonly text: string }
  /** The list holding the item whose first paragraph reads `text` gone, with every word it held. */
  | { readonly kind: "list-removed"; readonly text: string }
  /** The table row holding the cell that reads `text` gone, the table keeping its other rows. */
  | { readonly kind: "row-removed"; readonly text: string }
  /** The whole table holding the cell reading `text` gone. */
  | { readonly kind: "table-removed"; readonly text: string }
  /** `text` typed directly `edge` the text `quote`, in its block, and nothing else changed. */
  | {
      readonly kind: "typed";
      readonly text: string;
      readonly quote: string;
      readonly edge: "before" | "after";
    }
  /** Enter pressed at the end of `text`: the tree changed as the editor answers Enter there. */
  | { readonly kind: "enter"; readonly text: string }
  /** The step's added words pasted at the end of `text`, the first of them into its cell. */
  | { readonly kind: "pasted"; readonly text: string }
  /** The text `text` cut from its cell, every cell of the table kept. */
  | { readonly kind: "text-cut"; readonly text: string }
  /** The cells from the one reading `from` to the one reading `to` cut, every cell kept. */
  | { readonly kind: "cells-cut"; readonly from: string; readonly to: string }
  /** The paragraph whose whole text is `text` dragged onto the cell reading `cell`, as a person's
   *  drag in Chromium makes it: `text` leaves its paragraph, which stays empty, for a new cell
   *  immediately before that cell in its row; that cell keeps its own content; and table repair
   *  appends one empty cell to every other row (`draggedTableShape`, `step-edits.ts`). `text`
   *  enters no existing cell, and no cell holds two paragraphs. */
  | { readonly kind: "dragged-to-new-cell"; readonly text: string; readonly cell: string }
  /** The requested two-paragraph cell, recorded as not producible under the one-paragraph rule. */
  | { readonly kind: "cell-split"; readonly text: string }
  /** The list holding the item that reads `text` changed to a list of type `type`. */
  | { readonly kind: "list-retyped"; readonly text: string; readonly type: string }
  /** The item that reads `text` nested one level deeper. */
  | { readonly kind: "item-sunk"; readonly text: string }
  /** The item that reads `text` one level shallower. */
  | { readonly kind: "item-lifted"; readonly text: string }
  /** A paragraph of the step's added words inserted after the paragraph that reads `after`. */
  | { readonly kind: "paragraph-inserted"; readonly after: string }
  /** The whole document replaced by each corpus fixture of `with`, in order. */
  | { readonly kind: "document-replaced"; readonly with: readonly string[] };

/** A producer as the table knows it: whether it uses a page or an agent's API write, whether it
 *  requests a programmatic transaction, and the kinds of edit it targets. A schema-impossible
 *  transaction request assesses the rule instead of attempting an unchecked edit. */
export interface ProducerSpec {
  readonly by: "page" | "api";
  readonly programmatic: boolean;
  readonly makes: readonly StepEdit["kind"][];
}

/** Every producer a step names. `gestures.ts` drives each. The whole-table control first tries
 *  a node selection and Delete; if no click selects the table, it deletes its block as an agent.
 *  The selected producer decides which writer and topology that control records. */
export const producers = {
  "api-anchored-insert": { by: "api", makes: ["paragraph-inserted"], programmatic: false },
  "api-block-delete": {
    by: "api",
    makes: ["paragraph-removed", "item-removed", "table-removed"],
    programmatic: false,
  },
  "api-delete-row": { by: "api", makes: ["row-removed"], programmatic: false },
  "api-markdown-replace": { by: "api", makes: ["document-replaced"], programmatic: false },
  "cell-selection-cut": { by: "page", makes: ["cells-cut"], programmatic: false },
  "clipboard-paste": { by: "page", makes: ["pasted"], programmatic: false },
  "drag-across-cells-backspace": { by: "page", makes: ["cells-cut"], programmatic: false },
  "emptied-paragraph-join": { by: "page", makes: ["paragraph-removed"], programmatic: false },
  "item-node-selection-delete": { by: "page", makes: ["item-removed"], programmatic: false },
  "keyboard-cut": { by: "page", makes: ["text-cut"], programmatic: false },
  "keyboard-enter": { by: "page", makes: ["enter"], programmatic: false },
  "keyboard-shift-tab": { by: "page", makes: ["item-lifted"], programmatic: false },
  "keyboard-tab": { by: "page", makes: ["item-sunk"], programmatic: false },
  "keyboard-type": { by: "page", makes: ["typed"], programmatic: false },
  "list-selection-delete": { by: "page", makes: ["list-removed"], programmatic: false },
  "mod-slash-delete-row": { by: "page", makes: ["row-removed"], programmatic: false },
  "node-selection-delete": { by: "page", makes: ["paragraph-removed"], programmatic: false },
  "programmatic-delete": { by: "page", makes: ["paragraph-removed"], programmatic: true },
  "programmatic-set-node-markup": { by: "page", makes: ["list-retyped"], programmatic: true },
  "programmatic-two-paragraphs": { by: "page", makes: ["cell-split"], programmatic: true },
  "table-node-selection-delete": { by: "page", makes: ["table-removed"], programmatic: false },
  "table-menu-delete-row": { by: "page", makes: ["row-removed"], programmatic: false },
  "text-drag": { by: "page", makes: ["dragged-to-new-cell"], programmatic: false },
} as const satisfies Readonly<Record<string, ProducerSpec>>;

export type ProducerName = keyof typeof producers;

/** One writer's step. */
export interface WitnessStep {
  readonly writer: Writer;
  /** What the step does, in a sentence the record carries. */
  readonly does: string;
  /** The producers that make the step, in the order a row tries them; the last is the
   *  programmatic fallback where the case has one. */
  readonly producers: readonly ProducerName[];
  /** The edit each producer must make. */
  readonly edit: StepEdit;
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
  /** The first block left in the item after the two paragraphs are deleted. */
  readonly block?: ListBlock;
  readonly fixture: FixtureExpectation;
  readonly steps: readonly WitnessStep[];
  readonly orders: {
    readonly oneProcess: readonly OrderId[];
    readonly twoProcesses: readonly OrderId[];
  };
  readonly expected: "no loss" | "not producible";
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
] as const satisfies readonly ProducerName[];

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
  edit: { kind: "paragraph-removed", text: "ALPHA" },
  producers: paragraphDeleteProducers,
  writer: "A",
};

const deleteBravo: WitnessStep = {
  adds: [],
  deletes: deleting(["BRAVO"]),
  does: "deletes the item's second paragraph, BRAVO",
  edit: { kind: "paragraph-removed", text: "BRAVO" },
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
  edit: { kind: "paragraph-removed", text: "ALPHA" },
  producers: ["api-block-delete"],
  writer: "api",
};

const apiEditSteps: Record<ApiEdit, WitnessStep> = {
  "delete-p2": deleteBravo,
  "type-nested": {
    adds: [KEPT],
    deletes: deleting([]),
    does: `types ${KEPT} at the end of the nested list's item, CHARLIE DELTA`,
    edit: { edge: "after", kind: "typed", quote: "DELTA", text: KEPT },
    producers: ["keyboard-type"],
    writer: "B",
  },
  "type-p2": {
    adds: [KEPT],
    deletes: deleting([]),
    does: `types ${KEPT} at the end of the item's second paragraph, BRAVO`,
    edit: { edge: "after", kind: "typed", quote: "BRAVO", text: KEPT },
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
  edit: { kind: "row-removed", text: "H1" },
  producers: ["table-menu-delete-row", "mod-slash-delete-row"],
  writer,
});

const typeKeptInFirstBodyCell: WitnessStep = {
  adds: [KEPT],
  deletes: deleting([]),
  does: `types ${KEPT} at the start of the first body cell, **A1**`,
  edit: { edge: "before", kind: "typed", quote: "A1", text: KEPT },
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
    "T-drag-empty-type",
    [
      {
        adds: [],
        deletes: headerRow,
        does: "drags across every header cell then presses Backspace, emptying H1 and H2 while keeping the header row",
        edit: { from: "H1", kind: "cells-cut", to: "H2" },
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
        edit: { kind: "row-removed", text: "H1" },
        producers: ["api-delete-row"],
        writer: "api",
      },
      typeKeptInFirstBodyCell,
    ],
    true
  ),
];

/** The cell every cell producer acts on (the drag puts its text in a new cell before it), and the
 *  page beside it types `KEPT` in. */
const CELL = "B1";

const typeKeptInCell: WitnessStep = {
  adds: [KEPT],
  deletes: deleting([]),
  does: `types ${KEPT} at the start of the cell ${CELL}`,
  edit: { edge: "before", kind: "typed", quote: CELL, text: KEPT },
  producers: ["keyboard-type"],
  writer: "B",
};

/** The real cell producers, followed by the programmatic request the one-paragraph cell schema
 *  cannot produce. That request and its writer-alone controls record the schema, not content loss. */
const cellSteps: readonly (readonly [string, WitnessStep])[] = [
  [
    "C-enter",
    {
      adds: [],
      deletes: deleting([]),
      does: `presses Enter at the end of the cell ${CELL}'s text`,
      edit: { kind: "enter", text: CELL },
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
      edit: { kind: "pasted", text: CELL },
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
      edit: { kind: "text-cut", text: CELL },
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
      edit: { from: CELL, kind: "cells-cut", to: "B2" },
      producers: ["cell-selection-cut"],
      writer: "A",
    },
  ],
  [
    "C-drag",
    {
      adds: [],
      deletes: deleting([]),
      does: `drags the selected text of the paragraph Intro onto the cell ${CELL}: Intro leaves its paragraph, which stays empty, for a new cell immediately before ${CELL}'s cell, ${CELL} stays unchanged in its own cell, and table repair appends an empty cell to every other row`,
      edit: { cell: CELL, kind: "dragged-to-new-cell", text: "Intro" },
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
      edit: { after: CELL, kind: "paragraph-inserted" },
      producers: ["api-anchored-insert"],
      writer: "api",
    },
  ],
  [
    "C-programmatic",
    {
      adds: [],
      deletes: deleting([]),
      does: `checks the schema's refusal of a transaction that would make cell ${CELL} hold two paragraphs; attempts no transaction or raw Yjs frame`,
      edit: { kind: "cell-split", text: CELL },
      producers: ["programmatic-two-paragraphs"],
      writer: "A",
    },
  ],
];

const cellCases: WitnessCase[] = cellSteps.map(
  ([id, step]): WitnessCase => ({
    className: "cell-producers",
    expected: step.edit.kind === "cell-split" ? "not producible" : "no loss",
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
  edit: { edge: "after", kind: "typed", quote: "KTARGET", text: KEPT },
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
      edit: { kind: "document-replaced", with: ["witness-K-ordered", "witness-K-bullet"] },
      producers: ["api-markdown-replace"],
      writer: "api",
    },
    ["witness-K-ordered"]
  ),
  listCase("K-set-markup", "witness-K-bullet", {
    adds: [],
    deletes: deleting([]),
    does: "changes the list to an ordered list with a programmatic setNodeMarkup, since no command changes a list's type in place",
    edit: { kind: "list-retyped", text: "KTARGET", type: "ordered_list" },
    producers: ["programmatic-set-node-markup"],
    writer: "A",
  }),
  listCase("K-tab", "witness-K-bullet", {
    adds: [],
    deletes: deleting([]),
    does: "presses Tab in item 2, KTARGET (list-tab.ts)",
    edit: { kind: "item-sunk", text: "KTARGET" },
    producers: ["keyboard-tab"],
    writer: "A",
  }),
  listCase("K-shift-tab", "witness-K-nested", {
    adds: [],
    deletes: deleting([]),
    does: "presses Shift-Tab in the nested item, KTARGET",
    edit: { kind: "item-lifted", text: "KTARGET" },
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
        edit: { kind: "item-removed", text: "ALPHA" },
        producers: ["item-node-selection-delete"],
        writer: "A",
      },
    ]),
    control(of, "delete-item-api", [
      {
        adds: [],
        deletes: whole,
        does: "deletes the item's block by its id as an agent",
        edit: { kind: "item-removed", text: "ALPHA" },
        producers: ["api-block-delete"],
        writer: "api",
      },
    ]),
  ];
}

const deleteWholeTable: WitnessStep = {
  adds: [],
  deletes: { boxes: [], marks: tableFixture.marks, words: tableFixture.words.slice(1) },
  does: "selects the table node and presses Delete, or deletes the table block by id as an agent when the click does not select it",
  edit: { kind: "table-removed", text: "H1" },
  producers: ["table-node-selection-delete", "api-block-delete"],
  writer: "A",
};

const deleteWholeList: WitnessStep = {
  adds: [],
  deletes: deleting(listFixture.words.slice(1)),
  does: "selects the whole list and presses Delete",
  edit: { kind: "list-removed", text: "KFIRST" },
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
  control(caseNamed("T-menu-delete-type"), "delete-table", [deleteWholeTable]),
  ...cellCases.flatMap(aloneControls),
  control(caseNamed("C-enter"), "delete-table", [deleteWholeTable]),
  ...listKindCases.flatMap(aloneControls),
  control(caseNamed("K-tab"), "delete-list-whole", [deleteWholeList]),
  control(caseNamed("K-shift-tab"), "delete-list-whole", [deleteWholeList]),
];

/** The controls the one-process file runs outside witness mode (`DISPATCH_E2E_WITNESS` unset):
 *  for each class, those of one shape, the seed the class's first control starts from. Witness
 *  mode runs every control. */
export const oneShapeControls: readonly WitnessCase[] = (() => {
  const shapes = new Map<WitnessClass, string>();
  for (const control of witnessControls) {
    if (!shapes.has(control.className)) shapes.set(control.className, control.seed);
  }
  return witnessControls.filter((control) => shapes.get(control.className) === control.seed);
})();

/** The controls the two-process file runs outside witness mode: for each class, two of its one
 *  shape (`oneShapeControls`), the first writer alone and the deliberate delete of the whole
 *  container. The one-process rows run every one-shape control, and the witness Jobs run every
 *  control on two processes, so a run outside witness mode takes two of each class on two
 *  processes. */
export const twoProcessCiControls: readonly WitnessCase[] = (() => {
  const firstWriterAlone = ["A-alone", "api-alone"];
  const wholeContainerDelete = ["delete-item-node", "delete-table", "delete-list-whole"];
  const classes = [...new Set(oneShapeControls.map((control) => control.className))];
  return classes.flatMap((className) =>
    [firstWriterAlone, wholeContainerDelete].map((ids) => {
      const found = oneShapeControls.find(
        (control) => control.className === className && ids.includes(control.control?.id ?? "")
      );
      if (found === undefined) {
        throw new Error(`the one-shape controls of ${className} hold none of ${ids.join(", ")}`);
      }
      return found;
    })
  );
})();

/** A case and one of the orders it runs in. */
export interface CaseOrder {
  readonly case: WitnessCase;
  readonly order: OrderId;
}

/** The cases the two-process file runs outside witness mode, each in an order whose frames cross
 *  the relay between the two processes: one case with no measured loss from each class that has
 *  one (a cell producer, an API typing case, the drag over the header cells and a plain item
 *  holding an ordered list). The one-process rows run every case and guard each case's content,
 *  and the witness Jobs run every case in every order on two processes, so a run outside witness
 *  mode takes one case of each such class on two processes. */
export const twoProcessCiCases: readonly CaseOrder[] = [
  { case: caseNamed("C-enter"), order: "a-first" },
  { case: caseNamed("A-plain-type-p2"), order: "api-while-held" },
  { case: caseNamed("T-drag-empty-type"), order: "a-first" },
  { case: caseNamed("L-plain-ordered-list-only"), order: "a-first" },
];

/** One real-stack control (`witness control:<id>`, `stack-controls.ts`): its seed, what that seed
 *  holds, the word each page types through its editor right after a word of the seed, and the
 *  word an agent's write adds at the end where the control makes one. No typed word holds or is
 *  held in another word of the control. */
export interface RealStackControl {
  readonly id: "observer" | "store-gate";
  readonly seed: string;
  readonly fixture: FixtureExpectation;
  readonly typed: readonly {
    readonly writer: "A" | "B";
    readonly after: string;
    readonly word: string;
  }[];
  readonly agent?: string;
}

/** The two real-stack controls every witness collection runs first (`witness control:observer`
 *  and `witness control:store-gate`), each with its own seed: the raw observers receive the
 *  words the editor types, and the document lock holds storage at the seed while rooms apply. */
export const realStackControls: readonly RealStackControl[] = [
  {
    fixture: { boxes: [], marks: [], words: ["Intro", "OBSERVEONE", "OBSERVETWO"] },
    id: "observer",
    seed: "witness-control-observer",
    typed: [
      { after: "OBSERVEONE", word: "WATCHEDA", writer: "A" },
      { after: "OBSERVETWO", word: "WATCHEDB", writer: "B" },
    ],
  },
  {
    agent: "GATEAGENT",
    fixture: { boxes: [], marks: [], words: ["Intro", "GATEONE", "GATETWO"] },
    id: "store-gate",
    seed: "witness-control-store-gate",
    typed: [
      { after: "GATEONE", word: "GATEPAGEA", writer: "A" },
      { after: "GATETWO", word: "GATEPAGEB", writer: "B" },
    ],
  },
];

/** The orders `witnessCase` runs in on `processes` processes. `both-local` needs two rooms. */
export function ordersOf(witnessCase: WitnessCase, processes: 1 | 2): readonly OrderId[] {
  return processes === 1 ? witnessCase.orders.oneProcess : witnessCase.orders.twoProcesses;
}

/** The cases whose one-process record on `main` at ecd20586 is a measured loss, each with the
 *  link to the record document and the heading of its record there (`report.ts`). A row of such
 *  a case is `test.fixme` outside witness mode; the fix that keeps a case's content takes its
 *  entry out. */
export const knownLoss: ReadonlyMap<string, string> = new Map([
  [
    "A-checked-delete-p2",
    "dispatch://LINUX-3300/artifact/witness-api-delete-one-process-1-md, under the heading `A-checked-delete-p2 api-while-held, 1 process(es)`",
  ],
  [
    "A-plain-delete-p2",
    "dispatch://LINUX-3300/artifact/witness-api-delete-one-process-1-md, under the heading `A-plain-delete-p2 api-while-held, 1 process(es)`",
  ],
  [
    "A-unchecked-delete-p2",
    "dispatch://LINUX-3300/artifact/witness-api-delete-one-process-1-md, under the heading `A-unchecked-delete-p2 api-while-held, 1 process(es)`",
  ],
  [
    "K-markdown-replace",
    "dispatch://LINUX-3300/artifact/witness-list-kind-and-tab-one-process-md, under the heading `K-markdown-replace api-while-held, 1 process(es)`",
  ],
  [
    "K-set-markup",
    "dispatch://LINUX-3300/artifact/witness-list-kind-and-tab-one-process-md, under the heading `K-set-markup a-first, 1 process(es) — programmatic (A: programmatic-set-node-markup)`",
  ],
  [
    "K-shift-tab",
    "dispatch://LINUX-3300/artifact/witness-list-kind-and-tab-one-process-md, under the heading `K-shift-tab a-first, 1 process(es)`",
  ],
  [
    "K-tab",
    "dispatch://LINUX-3300/artifact/witness-list-kind-and-tab-one-process-md, under the heading `K-tab a-first, 1 process(es)`",
  ],
  [
    "L-checked-bullet-list-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-1-md, under the heading `L-checked-bullet-list-only a-first, 1 process(es)`",
  ],
  [
    "L-checked-bullet-list-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-2-md, under the heading `L-checked-bullet-list-siblings a-first, 1 process(es)`",
  ],
  [
    "L-checked-callout-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-2-md, under the heading `L-checked-callout-only a-first, 1 process(es)`",
  ],
  [
    "L-checked-callout-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-2-md, under the heading `L-checked-callout-siblings a-first, 1 process(es)`",
  ],
  [
    "L-checked-code-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-2-md, under the heading `L-checked-code-only a-first, 1 process(es)`",
  ],
  [
    "L-checked-code-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-2-md, under the heading `L-checked-code-siblings a-first, 1 process(es)`",
  ],
  [
    "L-checked-heading-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-2-md, under the heading `L-checked-heading-only a-first, 1 process(es)`",
  ],
  [
    "L-checked-heading-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-2-md, under the heading `L-checked-heading-siblings a-first, 1 process(es)`",
  ],
  [
    "L-checked-none-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-2-md, under the heading `L-checked-none-only a-first, 1 process(es)`",
  ],
  [
    "L-checked-none-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-3-md, under the heading `L-checked-none-siblings a-first, 1 process(es)`",
  ],
  [
    "L-checked-quote-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-3-md, under the heading `L-checked-quote-only a-first, 1 process(es)`",
  ],
  [
    "L-checked-quote-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-3-md, under the heading `L-checked-quote-siblings a-first, 1 process(es)`",
  ],
  [
    "L-checked-rule-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-3-md, under the heading `L-checked-rule-siblings a-first, 1 process(es)`",
  ],
  [
    "L-checked-table-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-3-md, under the heading `L-checked-table-only a-first, 1 process(es)`",
  ],
  [
    "L-checked-table-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-4-md, under the heading `L-checked-table-siblings a-first, 1 process(es)`",
  ],
  [
    "L-plain-bullet-list-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-4-md, under the heading `L-plain-bullet-list-only a-first, 1 process(es)`",
  ],
  [
    "L-plain-bullet-list-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-4-md, under the heading `L-plain-bullet-list-siblings a-first, 1 process(es)`",
  ],
  [
    "L-plain-callout-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-4-md, under the heading `L-plain-callout-only a-first, 1 process(es)`",
  ],
  [
    "L-plain-callout-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-4-md, under the heading `L-plain-callout-siblings a-first, 1 process(es)`",
  ],
  [
    "L-plain-code-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-4-md, under the heading `L-plain-code-only a-first, 1 process(es)`",
  ],
  [
    "L-plain-code-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-4-md, under the heading `L-plain-code-siblings a-first, 1 process(es)`",
  ],
  [
    "L-plain-heading-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-4-md, under the heading `L-plain-heading-only a-first, 1 process(es)`",
  ],
  [
    "L-plain-heading-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-5-md, under the heading `L-plain-heading-siblings a-first, 1 process(es)`",
  ],
  [
    "L-plain-quote-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-5-md, under the heading `L-plain-quote-only a-first, 1 process(es)`",
  ],
  [
    "L-plain-quote-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-5-md, under the heading `L-plain-quote-siblings a-first, 1 process(es)`",
  ],
  [
    "L-plain-table-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-6-md, under the heading `L-plain-table-only a-first, 1 process(es)`",
  ],
  [
    "L-plain-table-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-6-md, under the heading `L-plain-table-siblings a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-bullet-list-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-6-md, under the heading `L-unchecked-bullet-list-only a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-bullet-list-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-6-md, under the heading `L-unchecked-bullet-list-siblings a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-callout-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-6-md, under the heading `L-unchecked-callout-only a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-callout-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-6-md, under the heading `L-unchecked-callout-siblings a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-code-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-6-md, under the heading `L-unchecked-code-only a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-code-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-7-md, under the heading `L-unchecked-code-siblings a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-heading-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-7-md, under the heading `L-unchecked-heading-only a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-heading-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-7-md, under the heading `L-unchecked-heading-siblings a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-none-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-7-md, under the heading `L-unchecked-none-only a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-none-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-7-md, under the heading `L-unchecked-none-siblings a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-quote-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-7-md, under the heading `L-unchecked-quote-only a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-quote-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-8-md, under the heading `L-unchecked-quote-siblings a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-rule-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-8-md, under the heading `L-unchecked-rule-siblings a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-table-only",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-8-md, under the heading `L-unchecked-table-only a-first, 1 process(es)`",
  ],
  [
    "L-unchecked-table-siblings",
    "dispatch://LINUX-3300/artifact/witness-list-items-one-process-8-md, under the heading `L-unchecked-table-siblings a-first, 1 process(es)`",
  ],
  [
    "T-api-delete-row",
    "dispatch://LINUX-3300/artifact/witness-tables-one-process-md, under the heading `T-api-delete-row api-while-held, 1 process(es)`",
  ],
  [
    "T-menu-delete-type",
    "dispatch://LINUX-3300/artifact/witness-tables-one-process-md, under the heading `T-menu-delete-type a-first, 1 process(es)`",
  ],
]);
