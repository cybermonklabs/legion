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
 *  marks and box states less what the steps deleted and with what they added. The table names
 *  the intended preserved result and deliberate deletions (`PlacementExpectation.deleted`);
 *  expectations.ts chooses the row's release-limit or merge-base result. Remaining measured
 *  baseline losses skip outside witness mode through knownLoss. The two-paragraph cell request and
 *  its writer-alone controls instead record that the live schema cannot produce the step, with no
 *  content-loss conclusion. The drag onto a cell makes the table-shape change a person's drag
 *  makes, a new cell and the empty cells table repair adds, which its record names apart from the
 *  judgement (`record.ts`).
 *
 *  A case whose step replaces the block a word is typed in (a header-row delete, a Tab, a
 *  Shift-Tab, a list's retype or a Markdown replace) also names, for each order it runs in, where
 *  that word must stand once the run ends: the cell or item, its exact text, each word's marks,
 *  the item's box, and the table's or list's shape (`placement`, `placement.ts`). Each of its
 *  writer-alone controls names the same of its writer alone.
 *
 *  A case may also make steps before its held steps and after its run has settled, with no frame
 *  held (`before`, `after`): a deliberate delete undone before a peer moves the item, the typist's
 *  Undo and Redo after a carry. The judge holds every surface to the words all the steps leave in
 *  sum, so a word typed and then undone is neither added nor deleted (`netChange`, `judge.ts`),
 *  and to each task box a step flips flipped (`WitnessStep.toggles`).
 *
 *  The deliberate-delete report check (`witness c-report:<name>`, the two-process file) runs
 *  `reportRuns`, whose own cases stand outside `witnessCases`: each holds a page's deliberate
 *  delete, or its typing beside a Tab it takes in one catch-up, and the remote edit its structural
 *  carry answers with a compensating delete or the alignment's fallback, or, for a fresh character
 *  typed inside the copy, leaves as it came (`report-rows.ts`).
 *
 *  `e2e/__tests__/witness-cases.test.ts` holds this table to the inventory, one line at a time,
 *  and each seed to the words, marks and box states its case names. */

import type { BoxExpectation, Deletion, FixtureExpectation, MarkExpectation } from "./judge";
import type {
  DocumentBlock,
  ItemPlacement,
  ItemShape,
  ListShape,
  ListType,
  PlacedWord,
  PlacementExpectation,
} from "./placement";

/** The class a case belongs to; `report.ts` groups records by class and process count. */
export type WitnessClass =
  | "list-items"
  | "api-delete"
  | "tables"
  | "cell-producers"
  | "list-kind-and-tab"
  | "deliberate-delete-reports";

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
 *  - `alone`: one writer, for a control;
 *  - `b-offline`: B steps with its frames held both ways, its connections are severed so those
 *    frames are never sent, and it reconnects still held; the other writer's step reaches the
 *    room; then B's frames are released, so B's text reaches the room in its reconnect's
 *    SyncStep2 and the other writer's step reaches B in the room's;
 *  - `b-away`: the same, but B's reconnect reaches the server only once B's process's room holds
 *    the other writer's step, so the room relays B none of it and B takes it only in the answer
 *    to its SyncStep1, which ygo writes as Updates and a closing SyncStep2. */
export type OrderId =
  | "a-first"
  | "b-first"
  | "both-local"
  | "api-while-held"
  | "page-before-api"
  | "alone"
  | "b-offline"
  | "b-away";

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
  /** The header row holding the cell that reads `text` deleted by a transaction that promotes no
   *  row, which leaves the table with no header row until table repair promotes its first body row
   *  (`tableRepairPlugin`, proof-editor's table-repair.ts): the table one row shorter, its first
   *  row a header row holding what was its first body row's text. */
  | { readonly kind: "header-row-left-to-repair"; readonly text: string }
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
  /** The text `text` cut from its cell or item, every block of the tree kept. */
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
  /** The list holding the item that reads `text` retyped to each of `types` in turn, one write
   *  each, so the tree shows the last: `list-retyped` reads only the type a tree ends with, which
   *  a retype and a retype back leave as it was. Where it names `added`, the first write also
   *  adds an item reading `added.text` right after the item reading `added.after`, which may stand
   *  in a list nested in the retyped one, so that list changes too. */
  | {
      readonly kind: "list-retyped-in-turn";
      readonly text: string;
      readonly types: readonly ListType[];
      readonly added?: { readonly after: string; readonly text: string };
    }
  /** The item that reads `text` nested one level deeper. */
  | { readonly kind: "item-sunk"; readonly text: string }
  /** The item that reads `text` one level shallower. */
  | { readonly kind: "item-lifted"; readonly text: string }
  /** The item that reads `text` moved to stand directly `edge` its sibling that reads `of`, every
   *  other item of its list kept in its order, at the depth it had. */
  | {
      readonly kind: "item-moved";
      readonly text: string;
      readonly edge: "before" | "after";
      readonly of: string;
    }
  /** The top-level paragraph that reads `text` moved to stand directly after the top-level block
   *  that holds `after`, every other top-level block kept in its order. */
  | { readonly kind: "paragraph-moved"; readonly text: string; readonly after: string }
  /** The top-level list whose first item starts with `text` moved to stand directly after the
   *  top-level list whose first item starts with `after`, every other top-level block kept in its
   *  order. */
  | { readonly kind: "list-moved"; readonly text: string; readonly after: string }
  /** The box of the task item that reads `text` flipped, and nothing else changed. */
  | { readonly kind: "task-toggled"; readonly text: string }
  /** `text` typed directly after the first `quote`, and then the box of the task item that reads
   *  `toggled` flipped, in one held step: a page's two edits in two items of one list. */
  | {
      readonly kind: "typed-and-toggled";
      readonly quote: string;
      readonly text: string;
      readonly toggled: string;
    }
  /** `text`, which stood directly `edge` the text `quote`, gone, as an Undo of its typing takes
   *  it out, and nothing else changed. */
  | {
      readonly kind: "untyped";
      readonly text: string;
      readonly quote: string;
      readonly edge: "before" | "after";
    }
  /** The list item whose first paragraph reads `text`, which an earlier step deleted, back once. */
  | { readonly kind: "item-restored"; readonly text: string }
  /** A paragraph of the step's added words inserted after the paragraph that reads `after`. */
  | { readonly kind: "paragraph-inserted"; readonly after: string }
  /** The whole document replaced by each corpus fixture of `with`, in order. */
  | { readonly kind: "document-replaced"; readonly with: readonly string[] }
  /** `text`, which stood directly `edge` the text `quote`, taken out with Backspace, and nothing
   *  else changed: the page's deliberate delete of characters inside a block it keeps. */
  | {
      readonly kind: "character-deleted";
      readonly text: string;
      readonly quote: string;
      readonly edge: "before" | "after";
    }
  /** The item whose first paragraph reads `text`, a whole word, nested one level deeper, and
   *  `typed` typed directly `edge` the first `quote` inside that text: before the Tab where
   *  `typedFirst` holds, after it in the Tab's copy otherwise. One held step, so a page that takes
   *  the writer's frames in one catch-up takes the Tab's copy and the typing in one transaction. */
  | {
      readonly kind: "item-sunk-typed";
      readonly text: string;
      readonly typed: string;
      readonly quote: string;
      readonly edge: "before" | "after";
      readonly typedFirst: boolean;
    }
  /** The list item whose first paragraph reads `text`, or the table row holding a cell that reads
   *  `text`, kept by the page as a node with its block id, as a copy of it keeps it; the tree
   *  unchanged. */
  | { readonly kind: "node-saved"; readonly text: string }
  /** The node an earlier `node-saved` step of the same page kept for `text`, inserted with its
   *  block id right after the item whose first paragraph reads `after`, or the row holding a cell
   *  that reads `after`, as a paste of that kept copy, while no element of the tree holds that
   *  block id; the tree otherwise unchanged. */
  | { readonly kind: "saved-node-inserted"; readonly text: string; readonly after: string };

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
  "api-markdown-markers": { by: "api", makes: ["list-retyped-in-turn"], programmatic: false },
  "api-markdown-replace": { by: "api", makes: ["document-replaced"], programmatic: false },
  "api-move": { by: "api", makes: ["item-moved"], programmatic: false },
  "api-move-block": { by: "api", makes: ["paragraph-moved"], programmatic: false },
  "api-move-list": { by: "api", makes: ["list-moved"], programmatic: false },
  "api-replace-text": { by: "api", makes: ["typed"], programmatic: false },
  "cell-selection-cut": { by: "page", makes: ["cells-cut"], programmatic: false },
  "clipboard-paste": { by: "page", makes: ["pasted"], programmatic: false },
  "drag-across-cells-backspace": { by: "page", makes: ["cells-cut"], programmatic: false },
  "emptied-paragraph-join": { by: "page", makes: ["paragraph-removed"], programmatic: false },
  "item-node-selection-delete": { by: "page", makes: ["item-removed"], programmatic: false },
  "keyboard-backspace": { by: "page", makes: ["character-deleted"], programmatic: false },
  "keyboard-cut": { by: "page", makes: ["text-cut"], programmatic: false },
  "keyboard-enter": { by: "page", makes: ["enter"], programmatic: false },
  "keyboard-move-down": { by: "page", makes: ["item-moved"], programmatic: false },
  "keyboard-move-up": { by: "page", makes: ["item-moved"], programmatic: false },
  "keyboard-redo": { by: "page", makes: ["typed", "item-removed"], programmatic: false },
  "keyboard-shift-tab": { by: "page", makes: ["item-lifted"], programmatic: false },
  "keyboard-tab": { by: "page", makes: ["item-sunk"], programmatic: false },
  "keyboard-tab-type": { by: "page", makes: ["item-sunk-typed"], programmatic: false },
  "keyboard-type": { by: "page", makes: ["typed"], programmatic: false },
  "keyboard-type-toggle": { by: "page", makes: ["typed-and-toggled"], programmatic: false },
  "keyboard-undo": { by: "page", makes: ["untyped", "item-restored"], programmatic: false },
  "list-selection-delete": { by: "page", makes: ["list-removed"], programmatic: false },
  "mod-slash-delete-row": { by: "page", makes: ["row-removed"], programmatic: false },
  "node-selection-delete": { by: "page", makes: ["paragraph-removed"], programmatic: false },
  "outliner-drag": { by: "page", makes: ["item-moved"], programmatic: false },
  "programmatic-delete": { by: "page", makes: ["paragraph-removed"], programmatic: true },
  "programmatic-header-row-delete": {
    by: "page",
    makes: ["header-row-left-to-repair"],
    programmatic: true,
  },
  "programmatic-list-order": { by: "page", makes: ["list-retyped"], programmatic: true },
  "programmatic-paste-saved": { by: "page", makes: ["saved-node-inserted"], programmatic: true },
  "programmatic-save-node": { by: "page", makes: ["node-saved"], programmatic: true },
  "programmatic-set-node-markup": { by: "page", makes: ["list-retyped"], programmatic: true },
  "programmatic-sink-type": { by: "page", makes: ["item-sunk-typed"], programmatic: true },
  "programmatic-two-paragraphs": { by: "page", makes: ["cell-split"], programmatic: true },
  "table-node-selection-delete": { by: "page", makes: ["table-removed"], programmatic: false },
  "table-menu-delete-row": { by: "page", makes: ["row-removed"], programmatic: false },
  "task-toggle": { by: "page", makes: ["task-toggled"], programmatic: false },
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
  /** Each task box the step flips, as it stood before the step: the judge then holds every
   *  surface to the flipped state rather than reading the box as lost. */
  readonly toggles?: readonly BoxExpectation[];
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
  /** Steps made before the held steps, in order, with no frame held, each settled before the
   *  next: every writer has seen them when the held steps are made. A writer may have steps here
   *  and no held step. */
  readonly before?: readonly WitnessStep[];
  /** Steps made once the run has settled, in order, with no frame held, each settled before the
   *  next, such as the typist's Undo of what a carry put back. */
  readonly after?: readonly WitnessStep[];
  readonly orders: {
    readonly oneProcess: readonly OrderId[];
    readonly twoProcesses: readonly OrderId[];
  };
  readonly expected: "no loss" | "not producible";
  /** Where the case's typed word must stand on every surface once its run in each order has
   *  ended (`placementOf`, `placement.ts`), held after the judge's verdict (`witnessRow`). An
   *  order it names no placement for is held to the verdict alone. */
  readonly placement?: Readonly<Partial<Record<OrderId, PlacementExpectation>>>;
  /** For a case some of whose edits the spec leaves as `main` gives them: an API write into an
   *  element a page replaces at the same time (decision d-api-typist), or a page's edit in an
   *  element that the rewrite of an API move keeps and fills with another block's text. What
   *  `main` does with them in each order, as measured at the merge base; a row of this release
   *  asserts the same beside its placement (`rowExpectation`, `run.ts`). */
  readonly asAtMain?: Readonly<Partial<Record<OrderId, ResultAtMain>>>;
  /** Each fragment of a fixture word a decision of the spec leaves in a row of this release, in
   *  each order, `<kind> <text> within <text>` as the judge names it: d-boundary's seventh case
   *  keeps the header's own `1` beside a deleted `A1`. A row of this release requires exactly
   *  those duplicates (`rowExpectation`). */
  readonly keptFragments?: Readonly<Partial<Record<OrderId, readonly string[]>>>;
  /** For a case the witness child recorded no result of, or whose result names more than
   *  `measure-merge-base.ts` reads (such as another item's marks): what `main` gives in each
   *  order, the same in every topology, as measured at the merge base. A merge-base run asserts
   *  it, and the measurer writes no result of its own for the orders it names. */
  readonly atMergeBase?: Readonly<Partial<Record<OrderId, MeasuredResult>>>;
  /** Where set, why this release leaves the case as `main` gives it: every row asserts `main`'s
   *  measured result (`atMergeBase`). */
  readonly keepsMainResult?: string;
  /** Where set, the case stands for the no-marker compatibility limit alone, and this says why its
   *  row reads `main`'s result. The case runs only where b serves the previous release, with no
   *  rollback row (`topologiesOf`, `rollsBack`). Its row whose reconnecting page has its socket on
   *  b (`typist-on-b`) asserts `main`'s measured result (`atMergeBase`) for this reason, as every
   *  such row of a reconnecting order does (`noMarkerLimited`, `expectations.ts`); its other rows
   *  assert the change's. */
  readonly noMarkerLimit?: string;
}

/** What `main` does with the edits `WitnessCase.asAtMain` names. */
export interface ResultAtMain {
  /** Each loss every surface shows, named `<kind> <what>` as the judge names it: `word KAPI`, or
   *  `box checked=true of the item holding ASECOND`. */
  readonly lost: readonly string[];
  /** Whether the server refuses the API's write with `409 EDIT_LOST_TO_CONCURRENT_CHANGE`, as
   *  the page's replacement, applied while the write was parked, removed the text it writes. */
  readonly refused?: true;
}

/** A run's whole result: each loss every surface shows, named as `ResultAtMain.lost` names it,
 *  and where the text stands (`placementOf`), for a case that names where it stands. */
export interface MeasuredResult {
  readonly lost: readonly string[];
  /** Each run of a fixture word every surface shows inside other text, `<kind> <text> within
   *  <text>` as the judge names it: for a case `knownLoss` lists always, an empty list included;
   *  for any other case where main's result has any. */
  readonly duplicated?: readonly string[];
  /** Each text every surface shows beyond the words the fixture and the steps leave, `<kind>
   *  <text> within <text>` as the judge names it (`deleted word` or `other`): for a case
   *  `knownLoss` lists always, an empty list included, since it names no placement to say which
   *  words stand; for no other case. */
  readonly extra?: readonly string[];
  readonly placement?: PlacementExpectation;
  /** Whether the server refuses the API's write, as `ResultAtMain.refused` says. */
  readonly refused?: true;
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
/** The page orders with the typist offline while the other page's step reaches the room. */
const offlineOrders = {
  oneProcess: [...pageOrders.oneProcess, "b-offline"],
  twoProcesses: [...pageOrders.twoProcesses, "b-offline"],
} as const;
/** The order of a run of two pages of which only A makes a held step: B made its steps before the
 *  hold, and its queue holds no step, so the page orders that differ only in when that empty queue
 *  is released are one schedule. */
const oneHeldOrders = { oneProcess: ["a-first"], twoProcesses: ["a-first"] } as const;

function deleting(words: readonly string[], more: Partial<Deletion> = {}): Deletion {
  return { boxes: more.boxes ?? [], marks: more.marks ?? [], words };
}

/** `value` in each order `orders` names, on one process and on two. */
function inEveryOrder<Value>(
  orders: WitnessCase["orders"],
  value: Value
): Partial<Record<OrderId, Value>> {
  const every = [...orders.oneProcess, ...orders.twoProcesses];
  return Object.fromEntries(every.map((order) => [order, value]));
}

/** A word of a placement's target with the marks each of its characters carries. */
function placed(word: string, ...marks: string[]): PlacedWord {
  return { marks, word };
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

/** Why every row of a list item beside an ordered list asserts `main`'s result. */
export const orderedListItemKeptWhy =
  "as at main under R6: page A deletes a paragraph, which y-prosemirror's diff writes as ALPHA's " +
  "element taking BRAVO's text and block ID, beside the list-order plugin's labels; no edit of " +
  "R1, R3 or R4; LINUX-3418's R1 makes the deleted paragraph stay deleted";

/** Why every row of the only list item, beside a rule, asserts `main`'s result. */
export const ruleOnlyItemKeptWhy =
  "as at main under R6: page B writes its old item back after its redraw throws, no edit of R1, " +
  "R3 or R4; the item is left without its leading paragraph, out of scope (the repair child); " +
  "LINUX-3418 makes the deleted paragraph stay deleted";

/** What `main` reads in every order of an item it brings a deleted paragraph back into, and why
 *  this release leaves it so (`keepsMainResult`): beside an ordered list, the item reads BRAVO
 *  with its box and the ordered list; as the only item beside a rule, it reads ALPHA with its
 *  box. Every other item names neither. */
function itemAsAtMain(
  kind: ItemKind,
  block: ListBlock,
  place: ItemPlace
): Pick<WitnessCase, "atMergeBase" | "keepsMainResult"> {
  if (block === "ordered-list") {
    const nested: ListShape = { items: [item("CHARLIE DELTA")], type: "ordered_list" };
    const kept = item("BRAVO", kind === "plain" ? null : kind === "checked", nested);
    const list: ListShape = {
      items: place === "siblings" ? [item("SIBBEFORE"), kept, item("SIBAFTER")] : [kept],
      type: "bullet_list",
    };
    const placement: ItemPlacement = {
      document: ["Intro", list],
      item: "CHARLIE",
      list,
      words: [placed("CHARLIE"), placed("DELTA", "strong")],
    };
    return {
      atMergeBase: inEveryOrder(pageOrders, { lost: [], placement }),
      keepsMainResult: orderedListItemKeptWhy,
    };
  }
  if (block === "rule" && place === "only") {
    // A placement's item holds no block after its paragraph but a list, so the item holding the
    // rule is read as a top-level block of text ALPHA, and the judge alone holds its box.
    const placement: PlacementExpectation = {
      blocks: ["Intro", "ALPHA"],
      paragraph: "Intro",
      words: [placed("Intro")],
    };
    return {
      atMergeBase: inEveryOrder(pageOrders, { lost: [], placement }),
      keepsMainResult: ruleOnlyItemKeptWhy,
    };
  }
  return {};
}

const listItemCases: WitnessCase[] = itemKinds.flatMap((kind) =>
  listBlocks.flatMap((block) =>
    itemPlaces.map((place): WitnessCase => {
      const id = `L-${kind}-${block}-${place}`;
      return {
        ...itemAsAtMain(kind, block, place),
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

const cutA1InFirstBodyCell: WitnessStep = {
  adds: [],
  deletes: deleting(["A1"]),
  does: "selects the text A1 within the first body cell, **A1**, and cuts it",
  edit: { kind: "text-cut", text: "A1" },
  producers: ["keyboard-cut"],
  writer: "B",
};

/** The first body cell, `**A1**`, as the seed holds it; and with KEPT typed at its start, which
 *  takes the strong mark of the text it is typed before, so the cell reads `**KEPTA1**`. */
const strongA1: readonly PlacedWord[] = [placed("A1", "strong")];
const keptA1: readonly PlacedWord[] = [placed(KEPT, "strong"), ...strongA1];

/** The promoted header cell once the other page cut `A1` beside the promotion: the promotion
 *  rewrites `H1` into `**A1**` by a text diff that keeps the header's own `1`, marked strong as
 *  `A1` is, and writes the `A` new, which the carry deletes (the spec's `d-boundary`, its seventh
 *  case). */
const keptHeaderOne: readonly PlacedWord[] = [placed("1", "strong")];
/** The judge reads that `1` as a piece of the fixture words H1, A1 and B1. */
const keptHeaderOneFragment: readonly string[] = ["fragment 1 within 1"];

/** The table once its header row is deleted, which promotes the first body row into the header:
 *  its first header cell, the one the placement names, holds `first`'s words, which read `text`,
 *  with no space between them where it names none, and it holds every other cell once. */
function promotedHeader(
  first: readonly PlacedWord[],
  text = first.map(({ word }) => word).join("")
): PlacementExpectation {
  return {
    cell: { column: 0, row: 0 },
    table: {
      headerRows: 1,
      rows: [
        [text, "A2"],
        ["B1", "B2"],
      ],
    },
    words: first,
  };
}

/** The table the typist leaves alone: the header row kept, and KEPT at the start of `**A1**`. */
const typedBelowHeader: PlacementExpectation = {
  cell: { column: 0, row: 1 },
  table: {
    headerRows: 1,
    rows: [
      ["H1", "H2"],
      [`${KEPT}A1`, "A2"],
      ["B1", "B2"],
    ],
  },
  words: keptA1,
};

/** One table case, held in every order to `placement` where it names one. `T-api-delete-row`'s
 *  row 0 is the header row, the index `delete_row` takes for it (`pmdoc.DeleteTableRow`), and the
 *  page types into the first body cell, which that delete promotes into the header as the table
 *  menu's does. */
function tableCase(
  id: string,
  steps: readonly WitnessStep[],
  api: boolean,
  placement?: PlacementExpectation
): WitnessCase {
  const orders = api ? apiOrders : pageOrders;
  return {
    className: "tables",
    expected: "no loss",
    fixture: tableFixture,
    id,
    line: 3,
    orders,
    ...(placement === undefined ? {} : { placement: inEveryOrder(orders, placement) }),
    seed: TABLE_SEED,
    steps,
    uses: [],
  };
}

const apiDeleteHeaderRow: WitnessStep = {
  adds: [],
  deletes: headerRow,
  does: 'deletes row 0, the header row, with {"op":"delete_row","index":0} as an agent',
  edit: { kind: "row-removed", text: "H1" },
  producers: ["api-delete-row"],
  writer: "api",
};

const tableCases: WitnessCase[] = [
  tableCase(
    "T-menu-delete-type",
    [headerMenuDelete("A"), typeKeptInFirstBodyCell],
    false,
    promotedHeader(keptA1)
  ),
  // Each promotion writes the row it promotes; the two must leave each cell once, A1 strong.
  tableCase(
    "T-two-header-deletes",
    [headerMenuDelete("A"), headerMenuDelete("B")],
    false,
    promotedHeader(strongA1)
  ),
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
    [apiDeleteHeaderRow, typeKeptInFirstBodyCell],
    true,
    promotedHeader(keptA1)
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
    false,
    promotedHeader(keptA1)
  ),
];

/** A variant of a case of lines 3 and 5 that the structural edits' checks name, with where each of
 *  its writers alone leaves its text, for that writer's control (`alonePlacements`). */
interface Scenario {
  readonly case: WitnessCase;
  readonly alone: WriterPlacements;
}

/** A seed and what it holds as the judge reads it. */
interface Seed {
  readonly name: string;
  readonly fixture: FixtureExpectation;
}

/** The word the strong run of a strong-run seed holds after the word a page types beside, so a
 *  word typed right after that one is typed inside the run and takes its mark: `typed` puts text
 *  at the edge of a word, and at the edge of a run it may not. */
const STRONG_TAIL = "STRONGTAIL";

/** The text a strong run of a strong-run seed reads, `words` with no space between them and then
 *  its tail, and those words, each strong. */
function inRun(words: readonly string[]): {
  readonly text: string;
  readonly words: readonly PlacedWord[];
} {
  return {
    text: `${words.join("")} ${STRONG_TAIL}`,
    words: [...words, STRONG_TAIL].map((word) => placed(word, "strong")),
  };
}

const tableSeed: Seed = { fixture: tableFixture, name: TABLE_SEED };

/** The table seed whose first body cell is one strong run past A1: `**A1 STRONGTAIL**`. */
const strongTableSeed: Seed = {
  fixture: {
    boxes: [],
    marks: [
      { mark: "strong", word: "A1" },
      { mark: "strong", word: STRONG_TAIL },
    ],
    words: ["Intro", "H1", "H2", "A1", STRONG_TAIL, "A2", "B1", "B2"],
  },
  name: "witness-T-strong-run",
};

const typeKeptInsideStrongCell: WitnessStep = {
  adds: [KEPT],
  deletes: deleting([]),
  does: `types ${KEPT} right after A1, inside the strong run **A1 ${STRONG_TAIL}**`,
  edit: { edge: "after", kind: "typed", quote: "A1", text: KEPT },
  producers: ["keyboard-type"],
  writer: "B",
};

const strongCell = inRun(["A1"]);
const keptInStrongCell = inRun(["A1", KEPT]);

/** The table with its header row kept, its first body cell holding `words`, which read `text`. */
function belowHeader(words: readonly PlacedWord[], text: string): PlacementExpectation {
  return {
    cell: { column: 0, row: 1 },
    table: {
      headerRows: 1,
      rows: [
        ["H1", "H2"],
        [text, "A2"],
        ["B1", "B2"],
      ],
    },
    words,
  };
}

/** The table once its last body row, `B1 | B2`, is deleted, its first body cell holding `words`
 *  with no space between them. */
function withoutLastRow(words: readonly PlacedWord[]): PlacementExpectation {
  return {
    cell: { column: 0, row: 1 },
    table: {
      headerRows: 1,
      rows: [
        ["H1", "H2"],
        [words.map(({ word }) => word).join(""), "A2"],
      ],
    },
    words,
  };
}

const menuDeleteLastRow: WitnessStep = {
  adds: [],
  deletes: deleting(["B1", "B2"]),
  does: "deletes the last body row, B1 | B2, through the table menu (Edit table, then Delete row) with the caret in B1",
  edit: { kind: "row-removed", text: "B1" },
  producers: ["table-menu-delete-row"],
  writer: "A",
};

const apiDeleteLastRow: WitnessStep = {
  adds: [],
  deletes: deleting(["B1", "B2"]),
  does: 'deletes row 2, the last body row B1 | B2, with {"op":"delete_row","index":2} as an agent',
  edit: { kind: "row-removed", text: "B1" },
  producers: ["api-delete-row"],
  writer: "api",
};

/** One table variant, held in every order it runs in, the API's where it writes and the pages'
 *  otherwise, to `placement`, with the fragments `kept` names in every order. */
function tableScenario(
  id: string,
  seed: Seed,
  steps: readonly WitnessStep[],
  placement: PlacementExpectation,
  alone: WriterPlacements,
  kept?: readonly string[]
): Scenario {
  const orders = steps.some((step) => step.writer === "api") ? apiOrders : pageOrders;
  return {
    alone,
    case: {
      className: "tables",
      expected: "no loss",
      fixture: seed.fixture,
      id,
      line: 3,
      orders,
      placement: inEveryOrder(orders, placement),
      ...(kept === undefined ? {} : { keptFragments: inEveryOrder(orders, kept) }),
      seed: seed.name,
      steps,
      uses: [],
    },
  };
}

/** The table variants: KEPT typed inside a strong run beside each header-row delete; the API as
 *  one of two header-row deletes; a deliberate delete of the last body row, by a page and by the
 *  API, beside a page typing in the first body row; and the page's cut of A1, which holds beside
 *  each header-row delete while the header's own 1 that the promotion keeps stays, as at main. */
const tableScenarios: readonly Scenario[] = [
  tableScenario(
    "T-menu-delete-type-strong",
    strongTableSeed,
    [headerMenuDelete("A"), typeKeptInsideStrongCell],
    promotedHeader(keptInStrongCell.words, keptInStrongCell.text),
    {
      A: promotedHeader(strongCell.words, strongCell.text),
      B: belowHeader(keptInStrongCell.words, keptInStrongCell.text),
    }
  ),
  tableScenario(
    "T-api-delete-row-strong",
    strongTableSeed,
    [apiDeleteHeaderRow, typeKeptInsideStrongCell],
    promotedHeader(keptInStrongCell.words, keptInStrongCell.text),
    {
      api: promotedHeader(strongCell.words, strongCell.text),
      B: belowHeader(keptInStrongCell.words, keptInStrongCell.text),
    }
  ),
  // The API's promotion and the page's each write the row they promote; one copy of each cell.
  tableScenario(
    "T-two-header-deletes-api",
    tableSeed,
    [apiDeleteHeaderRow, headerMenuDelete("B")],
    promotedHeader(strongA1),
    { api: promotedHeader(strongA1), B: promotedHeader(strongA1) }
  ),
  tableScenario(
    "T-menu-delete-last-row",
    tableSeed,
    [menuDeleteLastRow, typeKeptInFirstBodyCell],
    withoutLastRow(keptA1),
    { A: withoutLastRow(strongA1), B: typedBelowHeader }
  ),
  tableScenario(
    "T-api-delete-last-row",
    tableSeed,
    [apiDeleteLastRow, typeKeptInFirstBodyCell],
    withoutLastRow(keptA1),
    { api: withoutLastRow(strongA1), B: typedBelowHeader }
  ),
  tableScenario(
    "T-menu-delete-cut",
    tableSeed,
    [headerMenuDelete("A"), cutA1InFirstBodyCell],
    promotedHeader(keptHeaderOne),
    { A: promotedHeader(strongA1), B: belowHeader([], "") },
    keptHeaderOneFragment
  ),
  tableScenario(
    "T-api-delete-cut",
    tableSeed,
    [apiDeleteHeaderRow, cutA1InFirstBodyCell],
    promotedHeader(keptHeaderOne),
    { api: promotedHeader(strongA1), B: belowHeader([], "") },
    keptHeaderOneFragment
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

/** The box of item 2 and the box of each item beside it, `null` for a plain item. */
interface Boxes {
  readonly target: boolean | null;
  readonly others: boolean | null;
}

const PLAIN: Boxes = { others: null, target: null };

/** Item 2's box `own`, and each other item's the opposite, as the task seeds hold them. */
function tasksOf(own: boolean): Boxes {
  return { others: !own, target: own };
}

/** An item of a list's shape, its box `checked`, with the list nested in it where it holds one. */
function item(text: string, checked: boolean | null = null, list?: ListShape): ItemShape {
  return list === undefined ? { checked, text } : { checked, list, text };
}

/** The seed's list as a bullet list, its item 2 reading `target`: KFIRST, `target`, KLAST. */
function bulletList(target: string, boxes: Boxes = PLAIN): ListShape {
  return {
    items: [item("KFIRST", boxes.others), item(target, boxes.target), item("KLAST", boxes.others)],
    type: "bullet_list",
  };
}

/** The same list retyped to an ordered list. */
function orderedList(target: string, boxes: Boxes = PLAIN): ListShape {
  return { ...bulletList(target, boxes), type: "ordered_list" };
}

/** The bullet list with item 2, reading `target`, nested in item 1 (`witness-K-nested`). */
function nestedList(target: string, boxes: Boxes = PLAIN): ListShape {
  const nested: ListShape = { items: [item(target, boxes.target)], type: "bullet_list" };
  return {
    items: [item("KFIRST", boxes.others, nested), item("KLAST", boxes.others)],
    type: "bullet_list",
  };
}

/** The bullet list with item 2, reading `target`, moved before KFIRST. */
function movedUp(target: string): ListShape {
  return { items: [item(target), item("KFIRST"), item("KLAST")], type: "bullet_list" };
}

/** The bullet list with item 2, reading `target`, moved after KLAST. */
function movedDown(target: string, boxes: Boxes = PLAIN): ListShape {
  return {
    items: [item("KFIRST", boxes.others), item("KLAST", boxes.others), item(target, boxes.target)],
    type: "bullet_list",
  };
}

/** The nested seed's list once item 1, KFIRST, holding the nested item reading `target`, is moved
 *  after KLAST. */
function nestingMovedDown(target: string): ListShape {
  const nested: ListShape = { items: [item(target)], type: "bullet_list" };
  return { items: [item("KLAST"), item("KFIRST", null, nested)], type: "bullet_list" };
}

/** The bullet list once its last item, KLAST, is gone, item 2 reading `target`. */
function withoutLast(target: string): ListShape {
  return { items: [item("KFIRST"), item(target)], type: "bullet_list" };
}

/** Item 2 as a placement's target: its words `words`, which read `text`, with no space between
 *  them where it names none (KTARGET alone, or with KEPT typed at its end), in the list `shape`
 *  makes of that text. */
function itemTwo(
  shape: (target: string) => ListShape,
  words: readonly PlacedWord[],
  text = words.map(({ word }) => word).join("")
): PlacementExpectation {
  return { item: "KTARGET", list: shape(text), words };
}

/** The seed's list once item 2 is gone, as a list of `type`, held by its first item, KFIRST, whose
 *  text no step changes. */
function withoutItemTwo(type: ListType = "bullet_list"): PlacementExpectation {
  return {
    item: "KFIRST",
    list: { items: [item("KFIRST"), item("KLAST")], type },
    words: [placed("KFIRST")],
  };
}

const typedTarget: readonly PlacedWord[] = [placed("KTARGET"), placed(KEPT)];
const untouchedTarget: readonly PlacedWord[] = [placed("KTARGET")];

/** `placement` with the whole document around its list: the seed's `Intro` above it. */
function inIntroDocument(placement: PlacementExpectation): PlacementExpectation {
  if (!("item" in placement)) throw new Error("only an item's placement has a list");
  return { ...placement, document: ["Intro", placement.list] };
}

/** One list case, held in each order to its entry of `placement`. */
function listCase(
  id: string,
  seed: string,
  step: WitnessStep,
  placement: Readonly<Partial<Record<OrderId, PlacementExpectation>>>,
  uses: readonly string[] = [],
  orders: WitnessCase["orders"] = step.writer === "api" ? apiOrders : pageOrders
): WitnessCase {
  return {
    className: "list-kind-and-tab",
    expected: "no loss",
    fixture: listFixture,
    id,
    line: 5,
    orders,
    placement,
    seed,
    steps: [step, typeKeptInTarget],
    uses,
  };
}

const markdownReplace: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "replaces the whole document with the ordered list (witness-K-ordered), then with the bullet list again (witness-K-bullet), as an agent",
  edit: { kind: "document-replaced", with: ["witness-K-ordered", "witness-K-bullet"] },
  producers: ["api-markdown-replace"],
  writer: "api",
};

/** The fixture producer's replace of the strong-run seed: item 2 is `**KTARGET STRONGTAIL**` in
 *  both lists it writes. */
const markdownReplaceStrong: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "replaces the whole document with the ordered list (witness-K-strong-run-ordered), then with the bullet list again (witness-K-strong-run), as an agent",
  edit: {
    kind: "document-replaced",
    with: ["witness-K-strong-run-ordered", "witness-K-strong-run"],
  },
  producers: ["api-markdown-replace"],
  writer: "api",
};

const setMarkupRetype: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "changes the list to an ordered list with a programmatic setNodeMarkup, since no command changes a list's type in place",
  edit: { kind: "list-retyped", text: "KTARGET", type: "ordered_list" },
  producers: ["programmatic-set-node-markup"],
  writer: "A",
};

const tabTarget: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "presses Tab in item 2, KTARGET (list-tab.ts)",
  edit: { kind: "item-sunk", text: "KTARGET" },
  producers: ["keyboard-tab"],
  writer: "A",
};

const shiftTabTarget: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "presses Shift-Tab in the nested item, KTARGET",
  edit: { kind: "item-lifted", text: "KTARGET" },
  producers: ["keyboard-shift-tab"],
  writer: "A",
};

const listKindCases: WitnessCase[] = [
  listCase(
    "K-markdown-replace",
    "witness-K-bullet",
    markdownReplace,
    // KEPT is carried into item 2 with its block ID in both orders. In `page-before-api` the
    // first replace is appended before the page's frames reach the room (the API process's
    // after-first-append pause), and the page's incoming frames, and with them its carry, stay
    // held until the API's write has answered for both replaces (`pageBeforeApi` in run.ts), so
    // neither replace is computed from a room state that shows KEPT: KEPT is concurrent with
    // both, as while the API's write is held.
    inEveryOrder(apiOrders, itemTwo(bulletList, typedTarget)),
    ["witness-K-ordered"]
  ),
  listCase(
    "K-set-markup",
    "witness-K-bullet",
    setMarkupRetype,
    inEveryOrder(pageOrders, itemTwo(orderedList, typedTarget))
  ),
  // Also with the typist offline while the Tab reaches the room: its text and the Tab cross in
  // the two SyncStep2 frames of its reconnect.
  listCase(
    "K-tab",
    "witness-K-bullet",
    tabTarget,
    inEveryOrder(offlineOrders, itemTwo(nestedList, typedTarget)),
    [],
    offlineOrders
  ),
  listCase(
    "K-shift-tab",
    "witness-K-nested",
    shiftTabTarget,
    inEveryOrder(pageOrders, itemTwo(bulletList, typedTarget))
  ),
];

const bulletSeed: Seed = { fixture: listFixture, name: "witness-K-bullet" };

const strongListFixture: FixtureExpectation = {
  boxes: [],
  marks: [
    { mark: "strong", word: "KTARGET" },
    { mark: "strong", word: STRONG_TAIL },
  ],
  words: ["Intro", "KFIRST", "KTARGET", STRONG_TAIL, "KLAST"],
};

/** The list seeds whose item 2 is one strong run past KTARGET, `**KTARGET STRONGTAIL**`: in the
 *  bullet list, and nested in item 1. */
const strongListSeed: Seed = { fixture: strongListFixture, name: "witness-K-strong-run" };
const strongNestedSeed: Seed = { fixture: strongListFixture, name: "witness-K-strong-run-nested" };

/** The task seeds: item 2 checked (`own`) or unchecked and the items beside it the opposite, in the
 *  bullet list, or nested in item 1, whose box then counts item 2's words among its own. */
function taskSeed(own: boolean, nested: boolean): Seed {
  const others = !own;
  return {
    fixture: {
      boxes: [
        { checked: others, words: nested ? ["KFIRST", "KTARGET"] : ["KFIRST"] },
        { checked: own, words: ["KTARGET"] },
        { checked: others, words: ["KLAST"] },
      ],
      marks: [],
      words: listFixture.words,
    },
    name: `witness-K-task-${own ? "checked" : "unchecked"}${nested ? "-nested" : ""}`,
  };
}

/** The list seed whose item 2 reads `KTARGET KDROP`, the word a page deletes from it. */
const dropSeed: Seed = {
  fixture: { boxes: [], marks: [], words: ["Intro", "KFIRST", "KTARGET", "KDROP", "KLAST"] },
  name: "witness-K-drop",
};

/** The list seed whose item 1, KFIRST, holds a nested list of item KTARGET. */
const nestedSeed: Seed = { fixture: listFixture, name: "witness-K-nested" };

/** The seed of three top-level paragraphs, PFIRST, PTARGET and PLAST. */
const paragraphSeed: Seed = {
  fixture: { boxes: [], marks: [], words: ["PFIRST", "PTARGET", "PLAST"] },
  name: "witness-P-paragraphs",
};

/** The paragraph seed's top-level blocks reading `blocks`, the one starting with `paragraph`
 *  holding `words`. */
function targetParagraph(
  blocks: readonly string[],
  words: readonly PlacedWord[],
  paragraph = "PTARGET"
): PlacementExpectation {
  return { blocks, paragraph, words };
}

/** The API's move of item 1, KFIRST, which holds the nested KTARGET, after KLAST: an item
 *  holding a nested list moved past one holding none. */
const apiMoveNestingItem: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: 'moves item 1, KFIRST, which holds the nested KTARGET, after KLAST with {"op":"move","block":…,"after":"block:…"} as an agent',
  edit: { edge: "after", kind: "item-moved", of: "KLAST", text: "KFIRST" },
  producers: ["api-move"],
  writer: "api",
};

/** The API's move of the top-level paragraph PTARGET after its sibling paragraph PLAST. */
const apiMoveTargetParagraph: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: 'moves the paragraph PTARGET after PLAST with {"op":"move","block":…,"after":"block:…"} as an agent',
  edit: { after: "PLAST", kind: "paragraph-moved", text: "PTARGET" },
  producers: ["api-move-block"],
  writer: "api",
};

const typeKeptInParagraph: WitnessStep = {
  adds: [KEPT],
  deletes: deleting([]),
  does: `types ${KEPT} at the end of the paragraph PTARGET`,
  edit: { edge: "after", kind: "typed", quote: "PTARGET", text: KEPT },
  producers: ["keyboard-type"],
  writer: "B",
};

/** The API's write of `KAPI` right after KDROP in item 2, `KTARGET KDROP`, away from the place a
 *  page types `KEPT`, so the two words' order depends on no client ID. */
const apiWordAfterDrop: WitnessStep = {
  adds: ["KAPI"],
  deletes: deleting([]),
  does: 'writes KAPI right after KDROP in item 2 with {"op":"replace","find":"KDROP","with":"KDROPKAPI"} as an agent',
  edit: { edge: "after", kind: "typed", quote: "KDROP", text: "KAPI" },
  producers: ["api-replace-text"],
  writer: "api",
};

/** Tab and typing with the writers swapped: an API order releases B's frames before the API's
 *  write in `page-before-api`, so B makes the replacement, and A's typing, released last in both
 *  orders, is unseen by B and carried once A takes B's Tab. */
const tabTargetByB: WitnessStep = { ...tabTarget, writer: "B" };
const typeKeptInTargetByA: WitnessStep = { ...typeKeptInTarget, writer: "A" };

/** The seed of two task lists of unchecked items, AFIRST, ASECOND, ATHIRD, and after the paragraph
 *  Middle the shorter BFIRST, BSECOND. */
const twoListsSeed: Seed = {
  fixture: {
    boxes: ["AFIRST", "ASECOND", "ATHIRD", "BFIRST", "BSECOND"].map((word) => ({
      checked: false,
      words: [word],
    })),
    marks: [],
    words: ["Intro", "AFIRST", "ASECOND", "ATHIRD", "Middle", "BFIRST", "BSECOND"],
  },
  name: "witness-K-two-lists",
};

/** The same two task lists with no block between them, two lists of one type side by side. */
const adjacentListsSeed: Seed = {
  fixture: {
    ...twoListsSeed.fixture,
    words: twoListsSeed.fixture.words.filter((word) => word !== "Middle"),
  },
  name: "witness-K-two-lists-adjacent",
};

/** `witness-K-two-lists` with a second word in ASECOND's item: ASECOND ADROP. */
const twoListsDropSeed: Seed = {
  fixture: {
    boxes: twoListsSeed.fixture.boxes.map((box) =>
      box.words[0] === "ASECOND" ? { ...box, words: ["ASECOND", "ADROP"] } : box
    ),
    marks: [],
    words: twoListsSeed.fixture.words.flatMap((word) =>
      word === "ASECOND" ? [word, "ADROP"] : [word]
    ),
  },
  name: "witness-K-two-lists-drop",
};

/** The API's move of the whole list AFIRST, ASECOND, ATHIRD past the shorter list after it. */
const apiMoveLongerList: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: 'moves the list of AFIRST, ASECOND and ATHIRD after the list of BFIRST and BSECOND with {"op":"move","block":…,"after":"block:…"} as an agent',
  edit: { after: "BFIRST", kind: "list-moved", text: "AFIRST" },
  producers: ["api-move-list"],
  writer: "api",
};

/** Page B's one held step on the list the API moves: KEPT typed into AFIRST and ASECOND's box
 *  checked, both in items main's rewrite keeps. */
const typeKeptAndCheckASecond: WitnessStep = {
  adds: [KEPT],
  deletes: deleting([]),
  does: `types ${KEPT} at the end of AFIRST, then presses Mod-Enter in ASECOND, which checks its unchecked box`,
  edit: { kind: "typed-and-toggled", quote: "AFIRST", text: KEPT, toggled: "ASECOND" },
  producers: ["keyboard-type-toggle"],
  toggles: [{ checked: false, words: ["ASECOND"] }],
  writer: "B",
};

/** Page A's one held step: KNEW typed into ATHIRD, the item main's rewrite writes again. */
const typeNewAfterAThird: WitnessStep = {
  adds: ["KNEW"],
  deletes: deleting([]),
  does: "types KNEW at the end of ATHIRD",
  edit: { edge: "after", kind: "typed", quote: "ATHIRD", text: "KNEW" },
  producers: ["keyboard-type"],
  writer: "A",
};

/** The list of AFIRST, ASECOND, ATHIRD with each item's text and box as given. */
function listA(first: string, second: ItemShape, third: string): ListShape {
  return { items: [item(first, false), second, item(third, false)], type: "bullet_list" };
}

/** The item ATHIRD, with KNEW typed after it where `knew` holds, in list A of `first` and
 *  `second`, which stands last in the document after the top-level blocks `before`. */
function athird(
  before: readonly DocumentBlock[],
  first: string,
  second: ItemShape,
  knew: boolean
): ItemPlacement {
  const list = listA(first, second, knew ? "ATHIRDKNEW" : "ATHIRD");
  return {
    document: [...before, list],
    item: "ATHIRD",
    list,
    words: knew ? [placed("ATHIRD"), placed("KNEW")] : [placed("ATHIRD")],
  };
}

/** The blocks above the moved list A on `witness-K-two-lists`: Intro, Middle and list B,
 *  untouched. */
const listBAfterMiddle: readonly DocumentBlock[] = [
  "Intro",
  "Middle",
  { items: [item("BFIRST", false), item("BSECOND", false)], type: "bullet_list" },
];

/** The blocks above the moved list A on `witness-K-two-lists-adjacent`: Intro and the element
 *  the rewrite kept, which reads list B and holds page B's word and box. */
const keptListB: readonly DocumentBlock[] = [
  "Intro",
  { items: [item("BFIRSTKEPT", false), item("BSECOND", true)], type: "bullet_list" },
];

/** The judge's names for the whole-list move's box changes a run loses: ASECOND's check, and
 *  BSECOND, which page B's check reaches in the kept element. */
const ASECOND_CHECKED = "box checked=true of the item holding ASECOND";
const BSECOND_UNCHECKED = "box checked=false of the item holding BSECOND";

/** Each writer of the whole-list move alone, where it leaves list A. */
const listMoveAlone: WriterPlacements = {
  A: {
    item: "ATHIRD",
    list: listA("AFIRST", item("ASECOND", false), "ATHIRDKNEW"),
    words: [placed("ATHIRD"), placed("KNEW")],
  },
  api: {
    item: "ATHIRD",
    list: listA("AFIRST", item("ASECOND", false), "ATHIRD"),
    words: [placed("ATHIRD")],
  },
  B: {
    item: "ATHIRD",
    list: listA("AFIRSTKEPT", item("ASECOND", true), "ATHIRD"),
    words: [placed("ATHIRD")],
  },
};

/** Page B's deliberate delete of the unchecked task item `text` of list A, its box with it, as a
 *  node selection and Delete. */
function deleteListAItem(text: string): WitnessStep {
  return {
    adds: [],
    deletes: deleting([text], { boxes: [{ checked: false, words: [text] }] }),
    does: `selects the item ${text} of list A as a node and presses Delete`,
    edit: { kind: "item-removed", text },
    producers: ["item-node-selection-delete"],
    writer: "B",
  };
}

const cutADropWord: WitnessStep = {
  adds: [],
  deletes: deleting(["ADROP"]),
  does: "selects the space and the word ADROP after ASECOND and cuts them",
  edit: { kind: "text-cut", text: " ADROP" },
  producers: ["keyboard-cut"],
  writer: "B",
};

/** A list A of unchecked items reading `texts`. */
function uncheckedList(...texts: string[]): ListShape {
  return { items: texts.map((text) => item(text, false)), type: "bullet_list" };
}

/** The item of `list` whose text starts with `target`, each word of its text placed. */
function itemOf(
  list: ListShape,
  target: string,
  document?: readonly DocumentBlock[]
): ItemPlacement {
  const text = list.items.find((each) => each.text.startsWith(target))?.text ?? target;
  return {
    ...(document === undefined ? {} : { document }),
    item: target,
    list,
    words: text.split(" ").map((word) => placed(word)),
  };
}

/** R7 in a whole-list move: page B's deliberate `step` on list A, `moved` before it and `kept`
 *  as the step leaves it, while the API moves the list. `main` undoes the step, so list A reads
 *  `moved` after list B. Elsewhere the step holds: the item `target` of list A stands in R7's
 *  document, unless the case says why this release keeps `main`'s result. */
function wholeListDeliberate(spec: {
  readonly id: string;
  readonly seed: Seed;
  readonly step: WitnessStep;
  readonly moved: readonly string[];
  readonly kept: readonly string[];
  readonly target: string;
  readonly keepsMainResult?: string;
}): Scenario {
  const kept = uncheckedList(...spec.kept);
  const moved = uncheckedList(...spec.moved);
  const placementAtMain = itemOf(moved, spec.target, [...listBAfterMiddle, moved]);
  const atMain: MeasuredResult = { lost: [], placement: placementAtMain };
  return listScenario({
    alone: { api: itemOf(moved, "ATHIRD"), B: itemOf(kept, spec.target) },
    atMergeBase: atMain,
    id: spec.id,
    ...(spec.keepsMainResult === undefined ? {} : { keepsMainResult: spec.keepsMainResult }),
    placement:
      spec.keepsMainResult === undefined
        ? itemOf(kept, spec.target, [...listBAfterMiddle, kept])
        : placementAtMain,
    seed: spec.seed,
    steps: [apiMoveLongerList, spec.step],
  });
}

const typeKeptInsideStrongItem: WitnessStep = {
  adds: [KEPT],
  deletes: deleting([]),
  does: `types ${KEPT} right after KTARGET, inside the strong run **KTARGET ${STRONG_TAIL}**`,
  edit: { edge: "after", kind: "typed", quote: "KTARGET", text: KEPT },
  producers: ["keyboard-type"],
  writer: "B",
};

const strongItem = inRun(["KTARGET"]);
const keptInStrongItem = inRun(["KTARGET", KEPT]);

const markersRetypeAndBack: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "reads the document's text and token, writes that text back with only the list's markers changed to an ordered list's, then reads and writes it again with a bullet list's markers, each write naming the token it read, as an agent",
  edit: { kind: "list-retyped-in-turn", text: "KTARGET", types: ["ordered_list", "bullet_list"] },
  producers: ["api-markdown-markers"],
  writer: "api",
};

/** The item the nested-list retype adds to the list nested in KFIRST, after KTARGET. */
const KNESTED = "KNESTED";

/** The marker retype of the nested seed's outer list, whose first write also adds an item to the
 *  list nested in KFIRST, so that nested list changes while the outer list changes its type: the
 *  retype keeps its block ID (spec v21's retype IDs: a changed untyped container keeps its own). */
const markersRetypeChangingNested: WitnessStep = {
  adds: [KNESTED],
  deletes: deleting([]),
  does: `reads the document's text and token, writes that text back with the outer list's markers changed to an ordered list's and ${KNESTED} added after KTARGET in the list nested in KFIRST, then reads and writes it again with a bullet list's markers, each write naming the token it read, as an agent`,
  edit: {
    added: { after: "KTARGET", text: KNESTED },
    kind: "list-retyped-in-turn",
    text: "KFIRST",
    types: ["ordered_list", "bullet_list"],
  },
  producers: ["api-markdown-markers"],
  writer: "api",
};

const replaceDeletingTarget: WitnessStep = {
  adds: [],
  deletes: deleting(["KTARGET"]),
  does: "replaces the whole document with the ordered list without item 2 (witness-K-ordered-without-target), as an agent",
  edit: { kind: "document-replaced", with: ["witness-K-ordered-without-target"] },
  producers: ["api-markdown-replace"],
  writer: "api",
};

const replaceRewritingTarget: WitnessStep = {
  adds: ["KREWRITTEN"],
  deletes: deleting(["KTARGET"]),
  does: "replaces the whole document with the ordered list whose item 2 reads KREWRITTEN (witness-K-ordered-rewritten), as an agent",
  edit: { kind: "document-replaced", with: ["witness-K-ordered-rewritten"] },
  producers: ["api-markdown-replace"],
  writer: "api",
};

/** The ordered list a replace leaves with item 2 rewritten to KREWRITTEN, held by KFIRST. */
const rewrittenList: PlacementExpectation = {
  item: "KFIRST",
  list: { items: [item("KFIRST"), item("KREWRITTEN"), item("KLAST")], type: "ordered_list" },
  words: [placed("KFIRST")],
};

const cutDropWord: WitnessStep = {
  adds: [],
  deletes: deleting(["KDROP"]),
  does: "selects the space and the word KDROP after KTARGET in item 2 and cuts them",
  edit: { kind: "text-cut", text: " KDROP" },
  producers: ["keyboard-cut"],
  writer: "B",
};

const deleteTargetItem: WitnessStep = {
  adds: [],
  deletes: deleting(["KTARGET"]),
  does: "selects item 2, KTARGET, as a node and presses Delete",
  edit: { kind: "item-removed", text: "KTARGET" },
  producers: ["item-node-selection-delete"],
  writer: "B",
};

const toggleTargetBox: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "presses Mod-Enter in item 2, KTARGET, which checks its unchecked box",
  edit: { kind: "task-toggled", text: "KTARGET" },
  producers: ["task-toggle"],
  toggles: [{ checked: false, words: ["KTARGET"] }],
  writer: "B",
};

const undoTyping: WitnessStep = {
  adds: [],
  deletes: deleting([KEPT]),
  does: `presses Mod-z once, which takes out the ${KEPT} the page last put in item 2: the carry's, which is an Undo step of its own`,
  edit: { edge: "after", kind: "untyped", quote: "KTARGET", text: KEPT },
  producers: ["keyboard-undo"],
  writer: "B",
};

const redoTyping: WitnessStep = {
  adds: [KEPT],
  deletes: deleting([]),
  does: `presses Mod-Shift-z once, which puts that ${KEPT} back`,
  edit: { edge: "after", kind: "typed", quote: "KTARGET", text: KEPT },
  producers: ["keyboard-redo"],
  writer: "B",
};

const undoItemDelete: WitnessStep = {
  adds: ["KTARGET"],
  deletes: deleting([]),
  does: "presses Mod-z once, which brings item 2, KTARGET, back",
  edit: { kind: "item-restored", text: "KTARGET" },
  producers: ["keyboard-undo"],
  writer: "B",
};

const redoItemDelete: WitnessStep = {
  adds: [],
  deletes: deleting(["KTARGET"]),
  does: "presses Mod-Shift-z once, which deletes item 2, KTARGET, again",
  edit: { kind: "item-removed", text: "KTARGET" },
  producers: ["keyboard-redo"],
  writer: "B",
};

const dragTargetUp: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "drags item 2, KTARGET, by its outliner handle to before KFIRST",
  edit: { edge: "before", kind: "item-moved", of: "KFIRST", text: "KTARGET" },
  producers: ["outliner-drag"],
  writer: "A",
};

const keyTargetUp: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "moves item 2, KTARGET, up with Alt-Shift-ArrowUp (Meta-Shift on macOS, outliner-keys.ts)",
  edit: { edge: "before", kind: "item-moved", of: "KFIRST", text: "KTARGET" },
  producers: ["keyboard-move-up"],
  writer: "A",
};

const keyTargetDown: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "moves item 2, KTARGET, down with Alt-Shift-ArrowDown (Meta-Shift on macOS, outliner-keys.ts)",
  edit: { edge: "after", kind: "item-moved", of: "KLAST", text: "KTARGET" },
  producers: ["keyboard-move-down"],
  writer: "A",
};

const apiMoveTarget: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: 'moves item 2, KTARGET, after KLAST with {"op":"move","block":…,"after":"block:…"} as an agent',
  edit: { edge: "after", kind: "item-moved", of: "KLAST", text: "KTARGET" },
  producers: ["api-move"],
  writer: "api",
};

/** The API's move of a top-level block, which this release's server rewrites in place as `main`'s
 *  does, beside no other writer: the ordinary edit whose stored document and Markdown must stay as
 *  at `main`. */
const apiMoveIntro: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: 'moves the paragraph Intro after the list with {"op":"move","block":…,"after":"block:…"} as an agent',
  edit: { after: "KFIRST", kind: "paragraph-moved", text: "Intro" },
  producers: ["api-move-block"],
  writer: "api",
};

const listOrderRetype: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "writes the first item's listType as ordered and each item's label in a programmatic transaction, as a list Milkdown's syncListOrderPlugin reads as ordered, whose appended transaction then retypes the list",
  edit: { kind: "list-retyped", text: "KTARGET", type: "ordered_list" },
  producers: ["programmatic-list-order"],
  writer: "A",
};

const deleteLastItem: WitnessStep = {
  adds: [],
  deletes: deleting(["KLAST"]),
  does: "selects the last item, KLAST, as a node and presses Delete",
  edit: { kind: "item-removed", text: "KLAST" },
  producers: ["item-node-selection-delete"],
  writer: "A",
};

const apiDeleteLastItem: WitnessStep = {
  adds: [],
  deletes: deleting(["KLAST"]),
  does: "deletes the last item's block, KLAST, by its id as an agent",
  edit: { kind: "item-removed", text: "KLAST" },
  producers: ["api-block-delete"],
  writer: "api",
};

/** One list variant: its seed (`witness-K-bullet` unless named), its held steps and the steps
 *  before and after them, the orders it runs in (the API's where it writes and the pages'
 *  otherwise, unless named), held in each to `placement`, on line 5 of the table unless named,
 *  and to `atMergeBase` where named. */
function listScenario(spec: {
  readonly id: string;
  readonly seed?: Seed;
  readonly line?: WitnessCase["line"];
  readonly before?: readonly WitnessStep[];
  readonly steps: readonly WitnessStep[];
  readonly after?: readonly WitnessStep[];
  readonly orders?: WitnessCase["orders"];
  readonly uses?: readonly string[];
  readonly placement: PlacementExpectation;
  readonly alone: WriterPlacements;
  readonly asAtMain?: WitnessCase["asAtMain"];
  readonly atMergeBase?: MeasuredResult;
  readonly keepsMainResult?: string;
}): Scenario {
  const api = spec.steps.some((step) => step.writer === "api");
  const orders = spec.orders ?? (api ? apiOrders : pageOrders);
  const seed = spec.seed ?? bulletSeed;
  const { atMergeBase } = spec;
  return {
    alone: spec.alone,
    case: {
      ...(spec.after === undefined ? {} : { after: spec.after }),
      ...(spec.before === undefined ? {} : { before: spec.before }),
      ...(spec.asAtMain === undefined ? {} : { asAtMain: spec.asAtMain }),
      ...(spec.keepsMainResult === undefined ? {} : { keepsMainResult: spec.keepsMainResult }),
      ...(atMergeBase === undefined ? {} : { atMergeBase: inEveryOrder(orders, atMergeBase) }),
      className: "list-kind-and-tab",
      expected: "no loss",
      fixture: seed.fixture,
      id: spec.id,
      line: spec.line ?? 5,
      orders,
      placement: inEveryOrder(orders, spec.placement),
      seed: seed.name,
      steps: spec.steps,
      uses: spec.uses ?? [],
    },
  };
}

/** A page that deliberately deletes item 2 and undoes it before `move` is made, beside it alone
 *  (the item stays, once) or beside the page's Redo of that delete (the mover's copy of the item
 *  is deleted, as the Redo deletes the item again). */
function deleteUndoScenarios(
  name: string,
  move: WitnessStep,
  moved: PlacementExpectation,
  type: ListType
): Scenario[] {
  const before = [deleteTargetItem, undoItemDelete];
  return [
    listScenario({
      alone: { A: moved, B: itemTwo(bulletList, untouchedTarget) },
      before,
      id: `K-undo-delete-${name}`,
      orders: oneHeldOrders,
      placement: moved,
      steps: [move],
    }),
    listScenario({
      alone: { A: moved, B: withoutItemTwo() },
      before,
      id: `K-redo-delete-${name}`,
      placement: withoutItemTwo(type),
      steps: [move, redoItemDelete],
    }),
  ];
}

/** R7: the other page's delete of a word or of the item, and its toggle of the item's box, hold
 *  in the item `move` writes, which `shape` places. */
function deliberateScenarios(
  id: string,
  move: WitnessStep,
  shape: (target: string, boxes?: Boxes) => ListShape
): Scenario[] {
  return [
    listScenario({
      alone: {
        [move.writer]: itemTwo(shape, [placed("KTARGET"), placed("KDROP")], "KTARGET KDROP"),
        B: itemTwo(bulletList, untouchedTarget),
      },
      id: `${id}-delete-word`,
      placement: itemTwo(shape, untouchedTarget),
      seed: dropSeed,
      steps: [move, cutDropWord],
    }),
    listScenario({
      alone: { [move.writer]: itemTwo(shape, untouchedTarget), B: withoutItemTwo() },
      id: `${id}-delete-item`,
      placement: withoutItemTwo(shape("KTARGET").type),
      steps: [move, deleteTargetItem],
    }),
    listScenario({
      alone: {
        [move.writer]: itemTwo((target) => shape(target, tasksOf(false)), untouchedTarget),
        B: itemTwo((target) => bulletList(target, { others: true, target: true }), untouchedTarget),
      },
      id: `${id}-toggle`,
      placement: itemTwo(
        (target) => shape(target, { others: true, target: true }),
        untouchedTarget
      ),
      seed: taskSeed(false, false),
      steps: [move, toggleTargetBox],
    }),
  ];
}

/** The list variants: KEPT inside a strong run, and a checked and an unchecked task item, beside a
 *  Tab, a Shift-Tab and the API's retype and retype back that changes only the list's markers; the
 *  marker-only retype on the plain list; replaces that delete or rewrite the typed item; a word,
 *  the item or its box changed by the other page while a Tab, the API's move, its retype and
 *  retype back or the list-order plugin's retype replaces the item; the typist's Undo and Redo of
 *  a carry; a deliberate delete undone, and redone, beside a Tab, a drag or a retype; the
 *  outliner's drag, Alt-Shift-Up and Alt-Shift-Down and the API's move of an item; the list-order
 *  plugin's retype; and a deliberate delete of the last item, by a page and by the API, beside a
 *  page typing in item 2. */
const listScenarios: readonly Scenario[] = [
  listScenario({
    alone: {
      A: itemTwo(nestedList, strongItem.words, strongItem.text),
      B: itemTwo(bulletList, keptInStrongItem.words, keptInStrongItem.text),
    },
    id: "K-tab-strong",
    placement: itemTwo(nestedList, keptInStrongItem.words, keptInStrongItem.text),
    seed: strongListSeed,
    steps: [tabTarget, typeKeptInsideStrongItem],
  }),
  listScenario({
    alone: {
      A: itemTwo(bulletList, strongItem.words, strongItem.text),
      B: itemTwo(nestedList, keptInStrongItem.words, keptInStrongItem.text),
    },
    id: "K-shift-tab-strong",
    placement: itemTwo(bulletList, keptInStrongItem.words, keptInStrongItem.text),
    seed: strongNestedSeed,
    steps: [shiftTabTarget, typeKeptInsideStrongItem],
  }),
  listScenario({
    alone: {
      api: itemTwo(bulletList, strongItem.words, strongItem.text),
      B: itemTwo(bulletList, keptInStrongItem.words, keptInStrongItem.text),
    },
    id: "K-markdown-markers-strong",
    placement: itemTwo(bulletList, keptInStrongItem.words, keptInStrongItem.text),
    seed: strongListSeed,
    steps: [markersRetypeAndBack, typeKeptInsideStrongItem],
  }),
  ...[true, false].flatMap((own): Scenario[] => {
    const box = own ? "checked" : "unchecked";
    const flat = (target: string) => bulletList(target, tasksOf(own));
    const nested = (target: string) => nestedList(target, tasksOf(own));
    return [
      listScenario({
        alone: { A: itemTwo(nested, untouchedTarget), B: itemTwo(flat, typedTarget) },
        id: `K-tab-${box}`,
        placement: itemTwo(nested, typedTarget),
        seed: taskSeed(own, false),
        steps: [tabTarget, typeKeptInTarget],
      }),
      listScenario({
        alone: { A: itemTwo(flat, untouchedTarget), B: itemTwo(nested, typedTarget) },
        id: `K-shift-tab-${box}`,
        placement: itemTwo(flat, typedTarget),
        seed: taskSeed(own, true),
        steps: [shiftTabTarget, typeKeptInTarget],
      }),
      listScenario({
        alone: { api: itemTwo(flat, untouchedTarget), B: itemTwo(flat, typedTarget) },
        id: `K-markdown-markers-${box}`,
        placement: itemTwo(flat, typedTarget),
        seed: taskSeed(own, false),
        steps: [markersRetypeAndBack, typeKeptInTarget],
      }),
    ];
  }),
  listScenario({
    alone: { api: itemTwo(bulletList, untouchedTarget), B: itemTwo(bulletList, typedTarget) },
    id: "K-markdown-markers",
    placement: itemTwo(bulletList, typedTarget),
    steps: [markersRetypeAndBack, typeKeptInTarget],
  }),
  // The replace deletes, or rewrites, the item the page types into: in both orders the typed word
  // stays deleted with it (R4's second sentence).
  listScenario({
    alone: { api: withoutItemTwo("ordered_list"), B: itemTwo(bulletList, typedTarget) },
    id: "K-markdown-replace-delete-item",
    placement: { ...withoutItemTwo("ordered_list"), deleted: [KEPT] },
    steps: [replaceDeletingTarget, typeKeptInTarget],
    uses: ["witness-K-ordered-without-target"],
  }),
  listScenario({
    alone: { api: rewrittenList, B: itemTwo(bulletList, typedTarget) },
    id: "K-markdown-replace-rewrite",
    placement: { ...rewrittenList, deleted: [KEPT] },
    steps: [replaceRewritingTarget, typeKeptInTarget],
    uses: ["witness-K-ordered-rewritten"],
  }),
  ...deliberateScenarios("K-tab", tabTarget, nestedList),
  ...deliberateScenarios("K-api-move", apiMoveTarget, movedDown),
  ...deliberateScenarios("K-markdown-markers", markersRetypeAndBack, bulletList),
  ...deliberateScenarios("K-list-order", listOrderRetype, orderedList),
  listScenario({
    after: [undoTyping],
    alone: { A: itemTwo(nestedList, untouchedTarget), B: itemTwo(bulletList, untouchedTarget) },
    id: "K-tab-undo",
    placement: itemTwo(nestedList, untouchedTarget),
    steps: [tabTarget, typeKeptInTarget],
  }),
  listScenario({
    after: [undoTyping, redoTyping],
    alone: { A: itemTwo(nestedList, untouchedTarget), B: itemTwo(bulletList, typedTarget) },
    id: "K-tab-redo",
    placement: itemTwo(nestedList, typedTarget),
    steps: [tabTarget, typeKeptInTarget],
  }),
  ...deleteUndoScenarios("tab", tabTarget, itemTwo(nestedList, untouchedTarget), "bullet_list"),
  ...deleteUndoScenarios("drag", dragTargetUp, itemTwo(movedUp, untouchedTarget), "bullet_list"),
  ...deleteUndoScenarios(
    "retype",
    setMarkupRetype,
    itemTwo(orderedList, untouchedTarget),
    "ordered_list"
  ),
  ...(
    [
      ["K-drag", dragTargetUp, movedUp],
      ["K-move-up", keyTargetUp, movedUp],
      ["K-move-down", keyTargetDown, movedDown],
      ["K-api-move", apiMoveTarget, movedDown],
    ] as const
  ).map(([id, move, shape]) =>
    listScenario({
      alone: {
        [move.writer]: itemTwo(shape, untouchedTarget),
        B: itemTwo(bulletList, typedTarget),
      },
      id,
      placement: itemTwo(shape, typedTarget),
      steps: [move, typeKeptInTarget],
    })
  ),
  // The same moves, with KEPT typed inside the strong run of the moved item.
  ...(
    [
      ["K-drag-strong", dragTargetUp, movedUp],
      ["K-move-up-strong", keyTargetUp, movedUp],
      ["K-move-down-strong", keyTargetDown, movedDown],
      ["K-api-move-strong", apiMoveTarget, movedDown],
    ] as const
  ).map(([id, move, shape]) =>
    listScenario({
      alone: {
        [move.writer]: itemTwo(shape, strongItem.words, strongItem.text),
        B: itemTwo(bulletList, keptInStrongItem.words, keptInStrongItem.text),
      },
      id,
      placement: itemTwo(shape, keptInStrongItem.words, keptInStrongItem.text),
      ...(move.writer === "api"
        ? {
            // The rewrite in place puts KEPT, typed inside the strong run, after KLAST's first
            // letter with no mark, as main's does (measured at the merge base): the judge reads K
            // and LAST as fragments of KLAST, and loses the word KLAST.
            atMergeBase: {
              duplicated: ["fragment K within KKEPTLAST", "fragment LAST within KKEPTLAST"],
              lost: ["word KLAST"],
              placement: {
                ...inIntroDocument({
                  item: "KTARGET",
                  list: {
                    items: [item("KFIRST"), item("KKEPTLAST"), item(strongItem.text)],
                    type: "bullet_list",
                  },
                  words: strongItem.words,
                }),
                others: [{ item: "KKEPTLAST", words: [placed("KKEPTLAST")] }],
              },
            },
          }
        : {}),
      seed: strongListSeed,
      steps: [move, typeKeptInsideStrongItem],
    })
  ),
  listScenario({
    alone: { A: itemTwo(orderedList, untouchedTarget), B: itemTwo(bulletList, typedTarget) },
    id: "K-list-order",
    placement: itemTwo(orderedList, typedTarget),
    steps: [listOrderRetype, typeKeptInTarget],
  }),
  ...(
    [
      ["K-list-order-strong", listOrderRetype],
      ["K-set-markup-strong", setMarkupRetype],
    ] as const
  ).map(([id, retype]) =>
    listScenario({
      alone: {
        A: itemTwo(orderedList, strongItem.words, strongItem.text),
        B: itemTwo(bulletList, keptInStrongItem.words, keptInStrongItem.text),
      },
      id,
      placement: itemTwo(orderedList, keptInStrongItem.words, keptInStrongItem.text),
      seed: strongListSeed,
      steps: [retype, typeKeptInsideStrongItem],
    })
  ),
  listScenario({
    alone: {
      api: itemTwo(bulletList, strongItem.words, strongItem.text),
      B: itemTwo(bulletList, keptInStrongItem.words, keptInStrongItem.text),
    },
    id: "K-markdown-replace-strong",
    placement: itemTwo(bulletList, keptInStrongItem.words, keptInStrongItem.text),
    seed: strongListSeed,
    steps: [markdownReplaceStrong, typeKeptInsideStrongItem],
    uses: ["witness-K-strong-run-ordered"],
  }),
  listScenario({
    alone: {
      api: itemTwo(nestingMovedDown, untouchedTarget),
      B: itemTwo(nestedList, typedTarget),
    },
    id: "K-api-move-nested",
    placement: itemTwo(nestingMovedDown, typedTarget),
    seed: nestedSeed,
    steps: [apiMoveNestingItem, typeKeptInTarget],
  }),
  listScenario({
    alone: {
      api: itemTwo(nestingMovedDown, strongItem.words, strongItem.text),
      B: itemTwo(nestedList, keptInStrongItem.words, keptInStrongItem.text),
    },
    id: "K-api-move-nested-strong",
    placement: itemTwo(nestingMovedDown, keptInStrongItem.words, keptInStrongItem.text),
    seed: strongNestedSeed,
    steps: [apiMoveNestingItem, typeKeptInsideStrongItem],
  }),
  // This release's server rewrites a moved paragraph in place, as main's does, and nothing is
  // replaced, so the row is an ordinary edit (line 6): the typing stays in the element it was
  // typed in, which now reads PLAST, on every surface in every topology.
  listScenario({
    alone: {
      api: targetParagraph(["PFIRST", "PLAST", "PTARGET"], [placed("PTARGET")]),
      B: targetParagraph(["PFIRST", "PTARGETKEPT", "PLAST"], [placed("PTARGET"), placed(KEPT)]),
    },
    id: "K-api-move-paragraph",
    line: 6,
    placement: targetParagraph(
      ["PFIRST", "PLASTKEPT", "PTARGET"],
      [placed("PLAST"), placed(KEPT)],
      "PLAST"
    ),
    seed: paragraphSeed,
    steps: [apiMoveTargetParagraph, typeKeptInParagraph],
  }),
  // A carries KEPT into the element that holds item 2's block id (R3), and the API's KAPI goes as
  // main's server leaves it: lost with the element it wrote into, or refused where B's Tab
  // reaches the server first.
  listScenario({
    alone: {
      A: itemTwo(
        bulletList,
        [placed("KTARGET"), placed(KEPT), placed("KDROP")],
        "KTARGETKEPT KDROP"
      ),
      api: itemTwo(
        bulletList,
        [placed("KTARGET"), placed("KDROP"), placed("KAPI")],
        "KTARGET KDROPKAPI"
      ),
      B: itemTwo(nestedList, [placed("KTARGET"), placed("KDROP")], "KTARGET KDROP"),
    },
    asAtMain: {
      "api-while-held": { lost: ["word KAPI"] },
      "page-before-api": { lost: ["word KAPI"], refused: true },
    },
    id: "K-tab-api-word",
    placement: itemTwo(
      nestedList,
      [placed("KTARGET"), placed(KEPT), placed("KDROP")],
      "KTARGETKEPT KDROP"
    ),
    seed: dropSeed,
    steps: [tabTargetByB, typeKeptInTargetByA, apiWordAfterDrop],
  }),
  // The API moves a whole list past a shorter one while page B types into one of its items and
  // checks another's box and page A types into a third. With a paragraph between the lists, both
  // servers write the moved list again, each item with its block id, and the carry keeps every
  // edit in its own item, which main loses. With the lists side by side, the rewrite keeps the
  // moved list's element and writes the other list's items into it: B's word and box stay in the
  // kept items, which then read BFIRST and BSECOND, as at main, and ATHIRD, written again with its
  // block id, takes A's word back, which main loses. Each document is the one measured at the head
  // and at the merge base.
  listScenario({
    alone: listMoveAlone,
    atMergeBase: {
      lost: [ASECOND_CHECKED, `word ${KEPT}`, "word KNEW"],
      placement: athird(listBAfterMiddle, "AFIRST", item("ASECOND", false), false),
    },
    id: "K-api-move-list",
    placement: athird(listBAfterMiddle, "AFIRSTKEPT", item("ASECOND", true), true),
    seed: twoListsSeed,
    steps: [apiMoveLongerList, typeKeptAndCheckASecond, typeNewAfterAThird],
  }),
  listScenario({
    alone: listMoveAlone,
    asAtMain: {
      "api-while-held": { lost: [ASECOND_CHECKED, BSECOND_UNCHECKED] },
      "page-before-api": { lost: [ASECOND_CHECKED, BSECOND_UNCHECKED] },
    },
    atMergeBase: {
      lost: [ASECOND_CHECKED, BSECOND_UNCHECKED, "word KNEW"],
      placement: athird(keptListB, "AFIRST", item("ASECOND", false), false),
    },
    id: "K-api-move-list-adjacent",
    placement: athird(keptListB, "AFIRST", item("ASECOND", false), true),
    seed: adjacentListsSeed,
    steps: [apiMoveLongerList, typeKeptAndCheckASecond, typeNewAfterAThird],
  }),
  // R7 in the same move: page B deletes ASECOND, ATHIRD, or ADROP, a word of ASECOND, while the
  // API moves list A. Page B's check of ASECOND's box is K-api-move-list's own step.
  wholeListDeliberate({
    id: "K-api-move-list-delete-second",
    keepsMainResult:
      "R7's limit, as at main: a deleted item that the rewrite writes into an element it keeps " +
      "comes back",
    kept: ["AFIRST", "ATHIRD"],
    moved: ["AFIRST", "ASECOND", "ATHIRD"],
    seed: twoListsSeed,
    step: deleteListAItem("ASECOND"),
    target: "ATHIRD",
  }),
  wholeListDeliberate({
    id: "K-api-move-list-delete-third",
    kept: ["AFIRST", "ASECOND"],
    moved: ["AFIRST", "ASECOND", "ATHIRD"],
    seed: twoListsSeed,
    step: deleteListAItem("ATHIRD"),
    target: "ASECOND",
  }),
  wholeListDeliberate({
    id: "K-api-move-list-delete-word",
    kept: ["AFIRST", "ASECOND", "ATHIRD"],
    moved: ["AFIRST", "ASECOND ADROP", "ATHIRD"],
    seed: twoListsDropSeed,
    step: cutADropWord,
    target: "ASECOND",
  }),
  ...[deleteLastItem, apiDeleteLastItem].map((remove) =>
    listScenario({
      alone: {
        [remove.writer]: itemTwo(withoutLast, untouchedTarget),
        B: itemTwo(bulletList, typedTarget),
      },
      id: remove.writer === "api" ? "K-api-delete-last-item" : "K-delete-last-item",
      placement: itemTwo(withoutLast, typedTarget),
      steps: [remove, typeKeptInTarget],
    })
  ),
];

/** The variants of lines 3 and 5. */
const scenarios: readonly Scenario[] = [...tableScenarios, ...listScenarios];

/** The cases of lines 1 to 5, in the table's order: the cases the witness began with, which the
 *  one-process file runs in every order outside witness mode too (`oneProcessCiRuns`). */
const lineCases: readonly WitnessCase[] = [
  ...listItemCases,
  ...apiDeleteCases,
  ...tableCases,
  ...cellCases,
  ...listKindCases,
];

/** The reason of a row of the no-marker limit (`noMarkerLimited`, `answerTakingFault`,
 *  `expectations.ts`). */
export const noMarkerLimitWhy =
  "the no-marker compatibility limit: B takes its reconnect's answer from the previous release, which heads it with no answer-start message, so B reads that answer's messages, and every live update that reaches it before the SyncStep2, with no carry for the item A's copy replaces, as main does";

/** K-tab-delete-word with B away while A's Tab reaches the room (`b-away`): B takes the Tab only in
 *  its reconnect's answer, A's copy in an Update and the delete of the item it replaces in the
 *  closing SyncStep2. B on b, in `@typist-on-b`, reads those two messages apart, and A's copy
 *  brings back the KDROP B cut, as at `main`. `main` has no carry, so no order changes its result:
 *  K-tab-delete-word's, as measured in every order it ran. B on a, in `@replacer-on-b`, takes the
 *  answer of a, which this release's server heads with the answer-start message; B then reads the
 *  two messages as one arrival, and its row holds KDROP cut. */
const noMarkerLimitCase: WitnessCase = {
  atMergeBase: {
    "b-away": {
      lost: [],
      placement: inIntroDocument(
        itemTwo(nestedList, [placed("KTARGET"), placed("KDROP")], "KTARGET KDROP")
      ),
    },
  },
  className: "list-kind-and-tab",
  expected: "no loss",
  fixture: dropSeed.fixture,
  id: "K-tab-delete-word-no-marker-limit",
  line: 5,
  noMarkerLimit: `${noMarkerLimitWhy}, and KDROP comes back as at main`,
  orders: { oneProcess: [], twoProcesses: ["b-away"] },
  placement: { "b-away": itemTwo(nestedList, untouchedTarget) },
  seed: dropSeed.name,
  steps: [tabTarget, cutDropWord],
  uses: [],
};

/** The cases of lines 1 to 5, the variants of lines 3 and 5, then the limit of a page of this
 *  release beside a process of the previous release. */
export const witnessCases: readonly WitnessCase[] = [
  ...lineCases,
  ...scenarios.map((scenario) => scenario.case),
  noMarkerLimitCase,
];

/** The document a whole table's or a whole list's delete leaves of its seed: Intro alone. */
const introAlone: PlacementExpectation = {
  blocks: ["Intro"],
  paragraph: "Intro",
  words: [placed("Intro")],
};

/** A control of `of`, `id` among its controls, making `steps` alone, after and before the steps
 *  `of` makes before and after its held steps with the same writers, and held to the placement
 *  `alone` where it names one. It runs in none of its case's orders, so it takes none of the
 *  case's placements. */
function control(
  of: WitnessCase,
  id: string,
  steps: readonly WitnessStep[],
  alone?: PlacementExpectation,
  sequenceWriter?: Writer
): WitnessCase {
  const { after: _after, before: _before, placement: _ofTheCase, ...shape } = of;
  const own = (sequence: readonly WitnessStep[] = []) =>
    sequence.filter(
      (step) => step.writer === sequenceWriter || steps.some((made) => made.writer === step.writer)
    );
  const before = own(of.before);
  const after = own(of.after);
  return {
    ...shape,
    ...(after.length === 0 ? {} : { after }),
    ...(before.length === 0 ? {} : { before }),
    control: { id, of: of.id },
    id: `control:${of.id}:${id}`,
    line: 6,
    orders: aloneOrders,
    ...(alone === undefined ? {} : { placement: { alone } }),
    steps,
  };
}

type WriterPlacements = Partial<Record<Writer, PlacementExpectation>>;

/** Where each writer's step of a case that names a placement leaves the case's text alone, for
 *  that writer's control: a header-row delete promotes A1 and A2, A1 strong; KEPT typed alone
 *  stands at the start of `**A1**` below the header row it kept, or at the end of KTARGET in the
 *  seed's list; and each list step moves or retypes KTARGET as it is. Each variant names its own
 *  (`Scenario.alone`). */
const alonePlacements: Readonly<Partial<Record<string, WriterPlacements>>> = {
  "K-markdown-replace": {
    api: itemTwo(bulletList, untouchedTarget),
    B: itemTwo(bulletList, typedTarget),
  },
  "K-set-markup": {
    A: itemTwo(orderedList, untouchedTarget),
    B: itemTwo(bulletList, typedTarget),
  },
  "K-shift-tab": {
    A: itemTwo(bulletList, untouchedTarget),
    B: itemTwo(nestedList, typedTarget),
  },
  "K-tab": {
    A: itemTwo(nestedList, untouchedTarget),
    B: itemTwo(bulletList, typedTarget),
  },
  "T-api-delete-row": { api: promotedHeader(strongA1), B: typedBelowHeader },
  "T-menu-delete-type": { A: promotedHeader(strongA1), B: typedBelowHeader },
  "T-repair-promote-type": { A: promotedHeader(strongA1), B: typedBelowHeader },
  "T-two-header-deletes": { A: promotedHeader(strongA1), B: promotedHeader(strongA1) },
  ...Object.fromEntries(scenarios.map((scenario) => [scenario.case.id, scenario.alone])),
};

/** Each writer of `of` alone, with the producer its case selected, held to the placement its
 *  writer leaves alone where the case names one (`alonePlacements`). */
function aloneControls(of: WitnessCase): WitnessCase[] {
  const placements = alonePlacements[of.id];
  const all = [...of.steps, ...(of.before ?? []), ...(of.after ?? [])];
  const writers = [...new Set(all.map(({ writer }) => writer))];
  return writers.map((writer) =>
    control(
      of,
      `${writer}-alone`,
      of.steps.filter((step) => step.writer === writer),
      placements?.[writer],
      writer
    )
  );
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

/** The negative controls of line 6: each writer alone for each case of lines 1 to 5, and a
 *  deliberate delete of the whole container for each shape the cases edit. A list item's shape is
 *  each block type as a checked item alone, and each kind of the item before a bullet list the
 *  API deletes from; the table's is the seed both the table and the cell cases share; a list's is
 *  the bullet list and the nested list. The checked items alone come first, so that the list
 *  items' one shape outside witness mode (`oneShapeControls`) holds their delete controls. */
const checkedItemsAlone = listBlocks.map(
  (block) => [block, caseNamed(`L-checked-${block}-only`)] as const
);

const lineControls: readonly WitnessCase[] = [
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
  control(caseNamed("T-menu-delete-type"), "delete-table", [deleteWholeTable], introAlone),
  ...cellCases.flatMap(aloneControls),
  control(caseNamed("C-enter"), "delete-table", [deleteWholeTable]),
  ...listKindCases.flatMap(aloneControls),
  control(caseNamed("K-tab"), "delete-list-whole", [deleteWholeList], introAlone),
  control(caseNamed("K-shift-tab"), "delete-list-whole", [deleteWholeList], introAlone),
  control(caseNamed("K-tab"), "api-move-paragraph", [apiMoveIntro]),
  // A retype whose nested list also changes: its kept IDs are the ones a changed nested list
  // shows, which the flat lists of the other retype controls hold none of (`keptRetypeIdFailures`).
  control(caseNamed("K-shift-tab"), "api-retype-nested", [markersRetypeChangingNested], {
    item: "KTARGET",
    list: {
      items: [
        item("KFIRST", null, {
          items: [item("KTARGET"), item(KNESTED)],
          type: "bullet_list",
        }),
        item("KLAST"),
      ],
      type: "bullet_list",
    },
    words: [placed("KTARGET")],
  }),
];

/** Every control: those of lines 1 to 5, then each of every variant's writers alone, the
 *  single-writer controls of the outliner's drag, its Alt-Shift moves and the API's move among
 *  them. */
export const witnessControls: readonly WitnessCase[] = [
  ...lineControls,
  ...scenarios.flatMap((scenario) => aloneControls(scenario.case)),
];

/** The controls the one-process file runs outside witness mode (`DISPATCH_E2E_WITNESS` unset):
 *  for each class, the controls of lines 1 to 5 of one shape, the seed the class's first control
 *  starts from. No variant's control is among them: outside witness mode the variants run as
 *  `oneProcessCiScenarios` names. Witness mode runs every control. */
export const oneShapeControls: readonly WitnessCase[] = (() => {
  const shapes = new Map<WitnessClass, string>();
  for (const control of lineControls) {
    if (!shapes.has(control.className)) shapes.set(control.className, control.seed);
  }
  return lineControls.filter((control) => shapes.get(control.className) === control.seed);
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
 *  one (a cell producer, an API typing case, the drag over the header cells, a plain item holding
 *  an ordered list and a Tab in a list), then three cases whose run at `main` failed on two
 *  processes (`mainResults`, `expectations.ts`), which this release fixes, each a fix of its own:
 *
 *  - `T-menu-delete-type both-local`: a page's header-row promotion beside KEPT typed in the row it
 *    promotes, both rooms applying before either stores; `main` lost KEPT;
 *  - `T-two-header-deletes both-local`: two pages' header-row promotions, both rooms applying
 *    before either stores; `main` wrote AA1 and AA2, and a page of this release keeps one copy;
 *  - `K-markdown-replace page-before-api`: the API's two replaces of the list on a, the first
 *    appended while the page's typing reaches b's room, the page's carry held until both are;
 *    `main` lost KEPT.
 *
 *  The one-process rows run every case of lines 1 to 5 and guard each case's content, and the
 *  witness Jobs run every case in every order on two processes, so a run outside witness mode
 *  takes one case of each such class and these fixes on two processes. */
export const twoProcessCiCases: readonly CaseOrder[] = [
  { case: caseNamed("C-enter"), order: "a-first" },
  { case: caseNamed("A-plain-type-p2"), order: "api-while-held" },
  { case: caseNamed("T-drag-empty-type"), order: "a-first" },
  { case: caseNamed("L-plain-ordered-list-only"), order: "a-first" },
  { case: caseNamed("K-tab"), order: "a-first" },
  { case: caseNamed("T-menu-delete-type"), order: "both-local" },
  { case: caseNamed("T-two-header-deletes"), order: "both-local" },
  { case: caseNamed("K-markdown-replace"), order: "page-before-api" },
];

/** The variants the one-process file runs outside witness mode, each in one order, after every
 *  case of lines 1 to 5 in every order (`oneProcessCiRuns`); witness mode runs every variant in
 *  every order. Each catches a bug none of the others does:
 *
 *  - `K-undo-delete-retype a-first`: a page's deliberate delete of item 2, undone before a peer's
 *    retype; a log that keeps the undone delete deletes the retyped copy of the item it restored;
 *  - `K-redo-delete-retype a-first`: the same delete redone beside the retype; a log that misses
 *    the Redo's delete keeps the peer's retyped copy of the item the page deleted again;
 *  - `K-api-move api-while-held`: the API's move of the item the page types in; a carry that
 *    answers only a page's move loses the typing beside an agent's;
 *  - `T-menu-delete-type-strong a-first`: KEPT typed inside a strong run of the row a header-row
 *    delete promotes; a carry that drops a run's marks leaves KEPT plain in the header;
 *  - `K-tab-checked a-first`: a Tab of a checked item beside typing in it; a copy or a carry that
 *    drops the box leaves the item unchecked. */
export const oneProcessCiScenarios: readonly CaseOrder[] = [
  { case: caseNamed("K-undo-delete-retype"), order: "a-first" },
  { case: caseNamed("K-redo-delete-retype"), order: "a-first" },
  { case: caseNamed("K-api-move"), order: "api-while-held" },
  { case: caseNamed("T-menu-delete-type-strong"), order: "a-first" },
  { case: caseNamed("K-tab-checked"), order: "a-first" },
];

/** Every case run the one-process file makes outside witness mode: each case of lines 1 to 5 in
 *  each of its orders, in the table's order, then the variants of `oneProcessCiScenarios`. */
export const oneProcessCiRuns: readonly CaseOrder[] = [
  ...lineCases.flatMap((entry) => ordersOf(entry, 1).map((order) => ({ case: entry, order }))),
  ...oneProcessCiScenarios,
];

/** The seed `witness-R-azb`: Intro, then a list whose second item reads `azb`. */
const azbSeed: Seed = {
  fixture: { boxes: [], marks: [], words: ["Intro", "RFIRST", "azb"] },
  name: "witness-R-azb",
};

/** The second item of `witness-R-fallback`, 999 a's, and the q's the other page types after them:
 *  with a K typed at its start the item is 1,000 characters, and the Tab's copy with the q's is
 *  2,001, more than any band within the alignment's size bound aligns. */
const FALLBACK_ITEM = "a".repeat(999);
const FALLBACK_TYPED = "q".repeat(1_002);

const fallbackSeed: Seed = {
  fixture: { boxes: [], marks: [], words: ["Intro", "RFIRST", FALLBACK_ITEM] },
  name: "witness-R-fallback",
};

/** The list of the report seeds once their second item is nested in RFIRST, reading `text`. */
function nestedUnderFirst(text: string): ListShape {
  return {
    items: [item("RFIRST", null, { items: [item(text)], type: "bullet_list" })],
    type: "bullet_list",
  };
}

const deleteTheZ: WitnessStep = {
  adds: ["ab"],
  deletes: deleting(["azb"]),
  does: "puts the caret right after the z of azb and presses Backspace: the page deletes the z on purpose",
  edit: { edge: "after", kind: "character-deleted", quote: "a", text: "z" },
  producers: ["keyboard-backspace"],
  writer: "B",
};

const tabThenTypeZ: WitnessStep = {
  adds: ["azb"],
  deletes: deleting(["ab"]),
  does: "presses Tab in the item ab, which writes the item's copy, then types a fresh z right after the copy's a",
  edit: {
    edge: "after",
    kind: "item-sunk-typed",
    quote: "a",
    text: "ab",
    typed: "z",
    typedFirst: false,
  },
  producers: ["keyboard-tab-type"],
  writer: "A",
};

const deleteTheB: WitnessStep = {
  adds: ["az"],
  deletes: deleting(["azb"]),
  does: "puts the caret at the end of azb, right after its b, and presses Backspace: the page deletes the b on purpose",
  edit: { edge: "after", kind: "character-deleted", quote: "az", text: "b" },
  producers: ["keyboard-backspace"],
  writer: "B",
};

const tabThenTypeBAtTheEnd: WitnessStep = {
  adds: ["azb"],
  deletes: deleting([]),
  does: "presses Tab in the item az, which writes the item's copy, then types a fresh b at the end of the copy",
  edit: {
    edge: "after",
    kind: "item-sunk-typed",
    quote: "az",
    text: "az",
    typed: "b",
    typedFirst: false,
  },
  producers: ["keyboard-tab-type"],
  writer: "A",
};

const keepItemTwo: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "keeps item 2, KTARGET, as a node with its block id, as a copy of it keeps it: a programmatic read of the page's own view",
  edit: { kind: "node-saved", text: "KTARGET" },
  producers: ["programmatic-save-node"],
  writer: "A",
};

const pasteItemTwo: WitnessStep = {
  adds: ["KTARGET"],
  deletes: deleting([]),
  does: "inserts the kept item 2 right after KFIRST, its block id kept, as a paste of the kept copy: a programmatic transaction of the page's own view",
  edit: { after: "KFIRST", kind: "saved-node-inserted", text: "KTARGET" },
  producers: ["programmatic-paste-saved"],
  writer: "A",
};

const keepLastRow: WitnessStep = {
  adds: [],
  deletes: deleting([]),
  does: "keeps the last body row, B1 | B2, as a node with its block id, as a copy of it keeps it: a programmatic read of the page's own view",
  edit: { kind: "node-saved", text: "B1" },
  producers: ["programmatic-save-node"],
  writer: "A",
};

const pasteLastRow: WitnessStep = {
  adds: ["B1", "B2"],
  deletes: deleting([]),
  does: "inserts the kept row right after the row of A1, its block id kept, as a paste of the kept copy: a programmatic transaction of the page's own view, since a clipboard paste of a row writes its cells' text and keeps no row",
  edit: { after: "A1", kind: "saved-node-inserted", text: "B1" },
  producers: ["programmatic-paste-saved"],
  writer: "A",
};

const typeKAtTheStart: WitnessStep = {
  adds: ["K"],
  deletes: deleting([]),
  does: "types K at the start of item 2's 999 a's",
  edit: { edge: "before", kind: "typed", quote: FALLBACK_ITEM, text: "K" },
  producers: ["keyboard-type"],
  writer: "B",
};

const typeQsThenTab: WitnessStep = {
  adds: [FALLBACK_TYPED],
  deletes: deleting([]),
  does: "appends 1,002 q's to item 2's 999 a's and nests the item under RFIRST, as Tab does, in one programmatic transaction of the page's own view, so its copy and the q's leave in one update",
  edit: {
    edge: "after",
    kind: "item-sunk-typed",
    quote: FALLBACK_ITEM,
    text: FALLBACK_ITEM,
    typed: FALLBACK_TYPED,
    typedFirst: true,
  },
  producers: ["programmatic-sink-type"],
  writer: "A",
};

/** What the compensating delete or the fallback of a report run reports, and the page that makes
 *  it (`report-rows.ts`); or, where `kept`, the other writer's fresh character that page keeps. */
export interface ReportExpectation {
  readonly writer: "A" | "B";
  readonly case: "fresh-character" | "paste" | "alignment-fallback";
  /** The seed's text of the list item, or of a cell of the row, whose block id the other
   *  writer's held step gives a fresh element: the Tab's copy, or the paste. */
  readonly element: string;
  /** For a fallback: the characters of the whole element and of its target, in that order. */
  readonly lengths?: readonly [number, number];
  /** The page deletes no fresh character and so reports nothing: one typed inside the copy, not
   *  at its end, is no copy of the page's logged delete
   *  (`packages/proof-editor/tests/structural-carry.test.ts`, case 8). */
  readonly kept?: true;
}

/** One row of the deliberate-delete report check: its name in the row's title
 *  (`witness c-report:<name>`), its case, the one order it runs in on two processes, and what it
 *  reports or keeps; none for a case of the table whose carry deletes nothing through the log. */
export interface ReportRun {
  readonly name: string;
  readonly case: WitnessCase;
  readonly order: OrderId;
  readonly report?: ReportExpectation;
}

/** A run of the report check whose case is its own: run on two processes in `order` alone, held to
 *  `placement` there. */
function reportRun(
  name: string,
  report: ReportExpectation,
  spec: {
    readonly id: string;
    readonly line: 3 | 5;
    readonly seed: Seed;
    readonly before?: readonly WitnessStep[];
    readonly steps: readonly WitnessStep[];
    readonly order: OrderId;
    readonly placement: PlacementExpectation;
  }
): ReportRun {
  const orders = { oneProcess: [], twoProcesses: [spec.order] };
  return {
    case: {
      ...(spec.before === undefined ? {} : { before: spec.before }),
      className: "deliberate-delete-reports",
      expected: "no loss",
      fixture: spec.seed.fixture,
      id: spec.id,
      line: spec.line,
      orders,
      placement: inEveryOrder(orders, spec.placement),
      seed: spec.seed.name,
      steps: spec.steps,
      uses: [],
    },
    name,
    order: spec.order,
    report,
  };
}

const fallbackText = `K${FALLBACK_ITEM}${FALLBACK_TYPED}`;

/** The runs of the deliberate-delete report check (`report-rows.ts`), each on two processes:
 *
 *  - `fresh-character-at-end`, the end-of-text case: B deletes the b at the end of azb on
 *    purpose, and A, which took that delete, Tabs the item and types a fresh b at the end of its
 *    copy while B is offline; B takes the copy and the fresh b in one catch-up frame of its
 *    reconnect, deletes the fresh b, reports it, and the item reads az;
 *  - `paste-list-item` and `paste-row`: A keeps item 2, or the last body row, with its block id; B
 *    deletes it on purpose, A takes the delete and pastes its kept copy back; B deletes the paste;
 *  - `alignment-fallback`: B, offline, types K at the start of 999 a's while A types 1,002 q's
 *    after them and nests the item in one transaction; B takes both in one catch-up frame, and
 *    its element of 1,000 characters and the copy's 2,001 take the fallback, which keeps the K at
 *    the copy's start;
 *  - `no-report-fresh-inside`: the same as the first, with the z of azb, and A's fresh z typed
 *    right after the copy's a; B keeps it, deletes nothing, reports nothing, and the item reads
 *    azb;
 *  - `no-report-carry`: K-tab's carry of KEPT into A's copy, which deletes nothing through the log;
 *  - `no-report-own-delete`: K-delete-last-item, a page's own deliberate delete of the last item.
 *
 *  The cases of the first five stand outside `witnessCases`; the last two are cases of the table. */
export const reportRuns: readonly ReportRun[] = [
  reportRun(
    "fresh-character-at-end",
    { case: "fresh-character", element: "azb", writer: "B" },
    {
      before: [deleteTheB],
      id: "R-fresh-character-at-end",
      line: 5,
      order: "b-offline",
      placement: {
        deleted: ["azb"],
        item: "az",
        list: nestedUnderFirst("az"),
        words: [placed("az")],
      },
      seed: azbSeed,
      steps: [tabThenTypeBAtTheEnd],
    }
  ),
  reportRun(
    "paste-list-item",
    { case: "paste", element: "KTARGET", writer: "B" },
    {
      before: [keepItemTwo, deleteTargetItem],
      id: "R-paste-list-item",
      line: 5,
      order: "a-first",
      placement: { ...withoutItemTwo(), deleted: ["KTARGET"] },
      seed: bulletSeed,
      steps: [pasteItemTwo],
    }
  ),
  reportRun(
    "paste-row",
    { case: "paste", element: "B1", writer: "B" },
    {
      before: [keepLastRow, { ...menuDeleteLastRow, writer: "B" }],
      id: "R-paste-row",
      line: 3,
      order: "a-first",
      placement: { ...withoutLastRow(strongA1), deleted: ["B1", "B2"] },
      seed: tableSeed,
      steps: [pasteLastRow],
    }
  ),
  reportRun(
    "alignment-fallback",
    {
      case: "alignment-fallback",
      element: FALLBACK_ITEM,
      lengths: [FALLBACK_ITEM.length + 1, FALLBACK_ITEM.length + FALLBACK_TYPED.length],
      writer: "B",
    },
    {
      id: "R-alignment-fallback",
      line: 5,
      order: "b-offline",
      placement: { item: "K", list: nestedUnderFirst(fallbackText), words: [placed(fallbackText)] },
      seed: fallbackSeed,
      steps: [typeQsThenTab, typeKAtTheStart],
    }
  ),
  reportRun(
    "no-report-fresh-inside",
    { case: "fresh-character", element: "azb", kept: true, writer: "B" },
    {
      before: [deleteTheZ],
      id: "R-fresh-character-inside",
      line: 5,
      order: "b-offline",
      placement: { item: "azb", list: nestedUnderFirst("azb"), words: [placed("azb")] },
      seed: azbSeed,
      steps: [tabThenTypeZ],
    }
  ),
  { case: caseNamed("K-tab"), name: "no-report-carry", order: "a-first" },
  { case: caseNamed("K-delete-last-item"), name: "no-report-own-delete", order: "a-first" },
];

/** The report rows the two-process file runs outside witness mode, tracking on: the fresh
 *  character at the end of the copy, whose action is the case alone after a catch-up a carry
 *  must take in one transaction, and the fallback, whose action also holds the two lengths.
 *  Witness mode runs every report run, each that reports also with tracking off. */
export const reportCiRuns: readonly ReportRun[] = reportRuns.filter(({ name }) =>
  ["fresh-character-at-end", "alignment-fallback"].includes(name)
);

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
