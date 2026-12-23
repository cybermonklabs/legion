import type { BoxExpectation, Deletion, FixtureExpectation, MarkExpectation } from "./judge";

export type WitnessClass =
  | "list-items"
  | "api-delete"
  | "tables"
  | "cell-producers"
  | "list-kind-and-tab";

export type Writer = "A" | "B" | "api";

export type OrderId =
  | "a-first"
  | "b-first"
  | "both-local"
  | "api-while-held"
  | "page-before-api"
  | "alone";

export type StepEdit =
  | { readonly kind: "paragraph-removed"; readonly text: string }
  | { readonly kind: "item-removed"; readonly text: string }
  | { readonly kind: "list-removed"; readonly text: string }
  | { readonly kind: "row-removed"; readonly text: string }
  | { readonly kind: "header-row-left-to-repair"; readonly text: string }
  | { readonly kind: "table-removed"; readonly text: string }
  | {
      readonly kind: "typed";
      readonly text: string;
      readonly quote: string;
      readonly edge: "before" | "after";
    }
  | { readonly kind: "enter"; readonly text: string }
  | { readonly kind: "pasted"; readonly text: string }
  | { readonly kind: "text-cut"; readonly text: string }
  | { readonly kind: "cells-cut"; readonly from: string; readonly to: string }
  | { readonly kind: "dragged-to-new-cell"; readonly text: string; readonly cell: string }
  | { readonly kind: "cell-split"; readonly text: string }
  | { readonly kind: "list-retyped"; readonly text: string; readonly type: string }
  | { readonly kind: "item-sunk"; readonly text: string }
  | { readonly kind: "item-lifted"; readonly text: string }
  | { readonly kind: "paragraph-inserted"; readonly after: string }
  | { readonly kind: "document-replaced"; readonly with: readonly string[] };

export interface ProducerSpec {
  readonly by: "page" | "api";
  readonly programmatic: boolean;
  readonly makes: readonly StepEdit["kind"][];
}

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
  "programmatic-header-row-delete": {
    by: "page",
    makes: ["header-row-left-to-repair"],
    programmatic: true,
  },
  "programmatic-set-node-markup": { by: "page", makes: ["list-retyped"], programmatic: true },
  "programmatic-two-paragraphs": { by: "page", makes: ["cell-split"], programmatic: true },
  "table-node-selection-delete": { by: "page", makes: ["table-removed"], programmatic: false },
  "table-menu-delete-row": { by: "page", makes: ["row-removed"], programmatic: false },
  "text-drag": { by: "page", makes: ["dragged-to-new-cell"], programmatic: false },
} as const satisfies Readonly<Record<string, ProducerSpec>>;

export type ProducerName = keyof typeof producers;

export interface WitnessStep {
  readonly writer: Writer;
  readonly does: string;
  readonly producers: readonly ProducerName[];
  readonly edit: StepEdit;
  readonly deletes: Deletion;
  readonly adds: readonly string[];
}

export interface WitnessCase {
  readonly id: string;
  readonly className: WitnessClass;
  readonly line: 1 | 2 | 3 | 4 | 5 | 6;
  readonly seed: string;
  readonly uses: readonly string[];
  readonly control?: { readonly of: string; readonly id: string };
  readonly block?: ListBlock;
  readonly fixture: FixtureExpectation;
  readonly steps: readonly WitnessStep[];
  readonly orders: {
    readonly oneProcess: readonly OrderId[];
    readonly twoProcesses: readonly OrderId[];
  };
  readonly expected: "no loss" | "not producible";
}

export const itemKinds = ["plain", "checked", "unchecked"] as const;
export type ItemKind = (typeof itemKinds)[number];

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

export const itemPlaces = ["only", "siblings"] as const;
export type ItemPlace = (typeof itemPlaces)[number];

export const apiEdits = ["delete-p2", "type-p2", "type-nested"] as const;
export type ApiEdit = (typeof apiEdits)[number];

export const KEPT = "KEPT";

export const paragraphDeleteProducers = [
  "node-selection-delete",
  "emptied-paragraph-join",
  "programmatic-delete",
] as const satisfies readonly ProducerName[];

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

function itemWords(block: ListBlock): string[] {
  return block === "rule" || block === "none"
    ? ["ALPHA", "BRAVO"]
    : ["ALPHA", "BRAVO", "CHARLIE", "DELTA"];
}

function itemMarks(block: ListBlock): MarkExpectation[] {
  return block === "rule" || block === "none" || block === "code" ? [] : [STRONG_DELTA];
}

function itemBoxes(kind: ItemKind, block: ListBlock): BoxExpectation[] {
  return kind === "plain" ? [] : [{ checked: kind === "checked", words: itemWords(block) }];
}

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
  tableCase(
    "T-repair-promote-type",
    [
      {
        adds: [],
        deletes: headerRow,
        does: "deletes the header row with a programmatic transaction that promotes no row, so table repair (tableRepairPlugin, proof-editor's table-repair.ts) promotes the first body row; no page action leaves a table with no header row: the table menu's Delete row promotes a body row itself (promotedHeader, table-commands.ts) and a cell selection's Backspace empties the header cells and keeps the row",
        edit: { kind: "header-row-left-to-repair", text: "H1" },
        producers: ["programmatic-header-row-delete"],
        writer: "A",
      },
      typeKeptInFirstBodyCell,
    ],
    false
  ),
];

const CELL = "B1";

const typeKeptInCell: WitnessStep = {
  adds: [KEPT],
  deletes: deleting([]),
  does: `types ${KEPT} at the start of the cell ${CELL}`,
  edit: { edge: "before", kind: "typed", quote: CELL, text: KEPT },
  producers: ["keyboard-type"],
  writer: "B",
};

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

function aloneControls(of: WitnessCase): WitnessCase[] {
  return of.steps.map((step) => control(of, `${step.writer}-alone`, [step]));
}

function caseNamed(id: string): WitnessCase {
  const found = witnessCases.find((candidate) => candidate.id === id);
  if (found === undefined) throw new Error(`the case table holds no case ${id}`);
  return found;
}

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

const checkedItemsAlone = listBlocks.map(
  (block) => [block, caseNamed(`L-checked-${block}-only`)] as const
);

export const witnessControls: readonly WitnessCase[] = [
  ...checkedItemsAlone.flatMap(([block, shape]) => [
    ...aloneControls(shape),
    ...itemDeleteControls(shape, "checked", block),
  ]),
  ...listItemCases
    .filter((item) => !checkedItemsAlone.some(([, shape]) => shape === item))
    .flatMap(aloneControls),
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

export const oneShapeControls: readonly WitnessCase[] = (() => {
  const shapes = new Map<WitnessClass, string>();
  for (const control of witnessControls) {
    if (!shapes.has(control.className)) shapes.set(control.className, control.seed);
  }
  return witnessControls.filter((control) => shapes.get(control.className) === control.seed);
})();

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

export interface CaseOrder {
  readonly case: WitnessCase;
  readonly order: OrderId;
}

export const twoProcessCiCases: readonly CaseOrder[] = [
  { case: caseNamed("C-enter"), order: "a-first" },
  { case: caseNamed("A-plain-type-p2"), order: "api-while-held" },
  { case: caseNamed("T-drag-empty-type"), order: "a-first" },
  { case: caseNamed("L-plain-ordered-list-only"), order: "a-first" },
];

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

export function ordersOf(witnessCase: WitnessCase, processes: 1 | 2): readonly OrderId[] {
  return processes === 1 ? witnessCase.orders.oneProcess : witnessCase.orders.twoProcesses;
}
