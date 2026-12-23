/**
 * prosemirror-tables' `tableEditing`, as `@milkdown/preset-gfm`'s `tableEditingPlugin` registers
 * it (`allowTableNodeSelection: true`, so a whole table can stay node-selected), whose repair
 * waits for this reader's first edit of a table rather than running on a load, or on another
 * writer's change that leaves the table lacking nothing but cells.
 *
 * `tableEditing` runs `fixTables` after every transaction that changes a table, and a table with a
 * header row alone reads, in the headless engine and in Go's parse
 * (`packages/envoy/internal/dispatch/pmdoc/parse.go`, `parseTable`), as that row and one empty
 * body row, which `fixTables` fills with a cell for each column. So, unwrapped, the live editor
 * would read such a table otherwise than every other reader of the same document, and its
 * binding would write that repair to the Yjs document as a version no one made.
 *
 * The repair runs after a local edit, a paste, a local undo and a redo, and skips a load and
 * another writer's change, so a table another writer sent waits for this reader's first edit of
 * it, as a table does after an open, and that edit changes the table in any case. A load is not
 * an edit: `loadDocument` (./document-load.ts), which `setMarkdown` and `setDocumentJSON`
 * load through, marks the transaction that loads their document with `DOCUMENT_LOAD_META`,
 * and so does the live document's first sync on each batch that builds it
 * (./progressive-build.ts, `place`). Nor is another writer's change an edit of this
 * reader's: y-prosemirror marks each change it applies from the Yjs document with
 * `ySyncPluginKey`'s `isChangeOrigin` (`sync-plugin.js`, `_typeChanged`), and the progressive
 * build marks another person's change it applies before the binding exists the same way
 * (./progressive-build.ts, `change`). A change a person makes in a live editor already carries
 * that editor's repair, so only a writer with no live editor, such as an agent writing through
 * the API, sends a header-only table, and every editor open on the document would otherwise
 * write the same repair, each as a version nobody made. y-prosemirror marks this reader's shared
 * undo or redo (./shared-undo.ts) `isChangeOrigin` too, with `isUndoRedoOperation` beside it, so
 * the skip reads both: a table such an undo or redo brings back, such as one the reader deleted,
 * is repaired as after any local change. Another writer's change waits for this reader's edit
 * only where each table the change changed (`eachChangedTable`) lacks nothing but cells, in which
 * `TableMap` finds no problem but a `missing` slot: a table it changed and left broken otherwise,
 * with no column or with two cells in one slot, is repaired as it arrives, as `tableEditing` alone
 * repairs it, which ./table-repair.ts relies on to remove a table whose columns concurrent deletes
 * took. A table the change did not change decides nothing, however broken, since the walk of the
 * changed tables never visits it (`eachChangedTable`).
 *
 * ProseMirror calls `appendTransaction` again with only the transactions appended since its last
 * call, each naming the transaction it was appended to as `appendedTransaction`
 * (`prosemirror-state`'s `applyTransaction`). The block-id plugin is registered after this one
 * and appends a transaction, unmarked, that stamps the blocks `setMarkdown` and
 * `setDocumentJSON` load (./editor/schema/block-ids-plugin.ts), so the guard reads the marks off
 * that root as well, as `./record-mark-history.ts` reads it: a guard reading only its own
 * transactions would let the repair run on that second call.
 *
 * No key and no drag takes a cell from a missing slot of an unrepaired table: a slot of the
 * table's grid that no cell fills, such as each of the two under a header row alone, or the one
 * after a short row's last cell, which prosemirror-tables' `TableMap` holds as `0`, the offset of
 * the table's first row. Its arrows take that `0` for the next cell, so the wrapped
 * `handleKeyDown` answers those arrows itself (`missingSlotArrows`), before `tableEditing`'s. A
 * cell selection, a drag's or any other, holds the cells of its rectangle as
 * `TableMap.cellsInRect` lists them, and the repository's patch of prosemirror-tables keeps that
 * list from naming a missing slot (`patches/prosemirror-tables@1.8.5.patch` at the root,
 * docs/upstream.md). A paste of cells reads every slot of the rectangle it writes, so the same
 * patch has `insertCells` repair the table first, in the paste's own transaction, with each
 * missing cell at the end of its row, since the paste has cut no row yet.
 *
 * The repair places a short row's missing cells by where the row comes from
 * (`repairChangedTables`). A row the edit made shorter than it was keeps prosemirror-tables'
 * placement, which puts the last such row's cells at its start where it is the table's first row
 * or follows the first such row: a deletion from the block before a table into its first cell
 * leaves each cell it kept over its own column. The header row a deletion removed, which
 * ProseMirror's fitting puts back empty because a table must open with one, is such a row too: it
 * is the table's header with its cells cut away, so a deletion from the block before a table into
 * a body row keeps that row's remaining cells over their columns. Every other short row takes its
 * missing cells at its end, as Markdown reads a short row and Go's parse pads it: a row that was
 * short before the edit, as a load keeps one, a row the edit brought in whole, as a pasted
 * Markdown table's, and each short row an Undo or a Redo gives back. An Undo or a Redo cuts no
 * row, whether prosemirror-history's (`isHistoryTransaction`) or y-prosemirror's shared one
 * (`isUndoRedoOperation`), and neither does a transaction appended to one: it gives back each row
 * as an earlier edit left it, though the row can hold fewer cells than it did before the Undo, as
 * a row a paste filled out does. So one Undo of a paste into a table with a short row gives each
 * cell back the column it held before the paste. prosemirror-history keeps the repair appended
 * to a local Undo in that Undo's event, so its Redo inverts both. For a shared Undo or Redo,
 * ./table-repair.ts writes the repair to Yjs after the binding's mutex is released and records
 * that write in the opposite operation's stack item, so one opposite operation also inverts the
 * repair. prosemirror-tables' own `fixTables` reads every short row
 * as one the edit cut, so the repair runs its `fixTable`, which the same patch exports, told which
 * rows the edit cut. y-prosemirror applies another writer's change as one replacement of the whole
 * document, so each row such a change brings counts as brought in whole.
 */

import { $prose } from "@milkdown/kit/utils";
import { isHistoryTransaction } from "@milkdown/prose/history";
import { keydownHandler } from "@milkdown/prose/keymap";
import type { Node as ProseMirrorNode, ResolvedPos } from "@milkdown/prose/model";
import {
  type Command,
  type EditorState,
  Plugin,
  Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/prose/state";
import {
  __fixTable,
  __normalizeSelection,
  CellSelection,
  TableMap,
  tableEditing,
} from "@milkdown/prose/tables";
import { Mapping } from "@milkdown/prose/transform";
import type { EditorView } from "@milkdown/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

/** The meta `loadDocument` (./document-load.ts) sets on the transaction that loads a document for
 *  `setMarkdown` and `setDocumentJSON`, and the live build (./progressive-build.ts) on each batch
 *  of the live document's first sync. It is not the `"document-load"` meta that
 *  ./editor/schema/block-ids-plugin.ts reads (`tr.getMeta("document-load")`), on which the
 *  block-id plugin stamps nothing, so the blocks `setMarkdown` and `setDocumentJSON` load still
 *  get their ids. */
export const DOCUMENT_LOAD_META = "proof-editor:document-load";

/** Whether `transaction`, or the transaction it was appended to, loads a document
 *  (`DOCUMENT_LOAD_META`). */
export function isADocumentLoad(transaction: Transaction): boolean {
  return (
    (transaction.getMeta("appendedTransaction") ?? transaction).getMeta(DOCUMENT_LOAD_META) === true
  );
}

/** Whether prosemirror-tables' `TableMap` finds in `table` no problem but a `missing` slot, which
 *  `fixTables` fills with an empty cell. */
function tableLacksOnlyCells(table: ProseMirrorNode): boolean {
  const { problems } = TableMap.get(table);
  if (problems === null) return true;
  for (let i = 0; i < problems.length; i++) if (problems[i].type !== "missing") return false;
  return true;
}

/** Calls `visit` with `node`, at `pos`, where it is a table, and else with each table inside it,
 *  until `visit` answers false; answers whether it went through. */
function eachTable(
  node: ProseMirrorNode,
  pos: number,
  visit: (table: ProseMirrorNode, pos: number) => boolean
): boolean {
  if (node.type.spec.tableRole === "table") return visit(node, pos);
  if (node.inlineContent) return true;
  for (let i = 0, at = pos + 1; i < node.childCount; i++) {
    const child = node.child(i);
    if (!eachTable(child, at, visit)) return false;
    at += child.nodeSize;
  }
  return true;
}

/** prosemirror-tables' `changedDescendants` (`src/fixtables.ts`), which it does not export,
 *  copied: calls `visit` with each table of `doc` it reads as changed against `before`, and the
 *  table's position, where `doc`'s content starts at `start`, until `visit` answers false; answers
 *  whether it went through. A table it reaches is not walked into, which misses nothing: a GFM
 *  cell holds a paragraph (`cellContent: "paragraph"`), never a table. */
function eachTableOfChangedDescendants(
  before: ProseMirrorNode,
  doc: ProseMirrorNode,
  start: number,
  visit: (table: ProseMirrorNode, pos: number) => boolean
): boolean {
  outer: for (let i = 0, j = 0, pos = start; i < doc.childCount; i++) {
    const child = doc.child(i);
    const at = pos;
    pos += child.nodeSize;
    for (let scan = j, end = Math.min(before.childCount, i + 3); scan < end; scan++) {
      if (before.child(scan) === child) {
        j = scan + 1;
        continue outer;
      }
    }
    const old = j < before.childCount ? before.child(j) : undefined;
    const went =
      old?.sameMarkup(child) && child.type.spec.tableRole !== "table" && !child.inlineContent
        ? eachTableOfChangedDescendants(old, child, at + 1, visit)
        : eachTable(child, at, visit);
    if (!went) return false;
  }
  return true;
}

/** The set of each `before`'s tables that `tablesOf` has made. `proofTableEditingPlugin` and
 *  ./table-repair.ts's `changedTables` read another writer's change against the same `before`, and
 *  ./table-cell-alignment.ts's `noneInHeaderCells` reads every change, so they share one set.
 *  ProseMirror nodes are immutable, so the set for a `before` never changes, and the map frees it
 *  with the old document. */
const tablesOfBefore = new WeakMap<ProseMirrorNode, Set<ProseMirrorNode>>();

/** Calls `visit` with each table `doc` changed against `before`, and the table's position, until
 *  `visit` answers false; answers whether it went through. A table counts as changed where `before`
 *  does not hold it by identity: y-prosemirror keeps the node of each Yjs type a change did not
 *  touch. prosemirror-tables' walk (`eachTableOfChangedDescendants`) alone would visit a table
 *  `before` holds where a deletion of three or more blocks before it moved it out of the walk's
 *  range, since the walk looks for a block's node in `before` no more than two blocks past the
 *  block's index in `doc`. With the identity check the walk decides no visit: it only skips the
 *  blocks it finds unchanged, so the set of `before`'s tables is made only when the walk first
 *  reaches a table, once per `before` (`tablesOf`). */
export function eachChangedTable(
  before: ProseMirrorNode,
  doc: ProseMirrorNode,
  visit: (table: ProseMirrorNode, pos: number) => boolean
): boolean {
  return eachTableOfChangedDescendants(before, doc, 0, (table, pos) => {
    return tablesOf(before).has(table) || visit(table, pos);
  });
}

/** Each table of `before`, made once for each `before` (`tablesOfBefore`). */
export function tablesOf(before: ProseMirrorNode): Set<ProseMirrorNode> {
  const known = tablesOfBefore.get(before);
  if (known !== undefined) return known;
  const tables = new Set<ProseMirrorNode>();
  eachTable(before, -1, (old) => {
    tables.add(old);
    return true;
  });
  tablesOfBefore.set(before, tables);
  return tables;
}

/** Whether each table that `doc` changed against `before` (`eachChangedTable`) lacks nothing but
 *  cells (`tableLacksOnlyCells`), true where it changed none. A table the change did not change is
 *  not read however broken it is. */
function lacksOnlyCells(before: ProseMirrorNode, doc: ProseMirrorNode): boolean {
  return eachChangedTable(before, doc, tableLacksOnlyCells);
}

/** Whether the repair waits for this reader's first edit after `transactions`, which took the
 *  document from `before` to `doc`, read off each one or off the transaction it was appended to:
 *  after a document load, or after another writer's change where each table the change changed
 *  (`eachChangedTable`) lacks nothing but cells (`lacksOnlyCells`). */
function waitsForAnEdit(
  transactions: readonly Transaction[],
  before: ProseMirrorNode,
  doc: ProseMirrorNode
): boolean {
  let byAnotherWriter = false;
  for (const transaction of transactions) {
    if (isADocumentLoad(transaction)) return true;
    const root: Transaction = transaction.getMeta("appendedTransaction") ?? transaction;
    const sync = root.getMeta(ySyncPluginKey) as
      | { isChangeOrigin?: boolean; isUndoRedoOperation?: boolean }
      | undefined;
    byAnotherWriter ||= sync?.isChangeOrigin === true && sync.isUndoRedoOperation !== true;
  }
  return byAnotherWriter && lacksOnlyCells(before, doc);
}

/** The map from the document `transactions` made back to the one they started from. */
function mappingBack(transactions: readonly Transaction[]): Mapping {
  const forward = new Mapping();
  for (const transaction of transactions) forward.appendMapping(transaction.mapping);
  return forward.invert();
}

/**
 * The node of `role` (prosemirror-tables' `tableRole`) that `before` held where the edit that
 * `back` maps back from kept the token that opens `node`, at `pos` in its document, or the one that
 * closes it, which `back` then maps without deleting it: a deletion from the block before a table
 * into its first cell replaces the first row's opening and keeps its closing, and one across two
 * rows keeps the first row's opening and the second row's closing. A node the edit brought in
 * whole kept neither, and has none.
 */
function keptFrom(
  node: ProseMirrorNode,
  pos: number,
  back: Mapping,
  before: ProseMirrorNode,
  role: "row" | "table"
): ProseMirrorNode | null {
  const opening = back.mapResult(pos, 1);
  const atOpening = opening.deleted ? null : before.nodeAt(opening.pos);
  if (atOpening?.type.spec.tableRole === role) return atOpening;
  const closing = back.mapResult(pos + node.nodeSize, -1);
  const atClosing = closing.deleted ? null : before.resolve(closing.pos).nodeBefore;
  return atClosing?.type.spec.tableRole === role ? atClosing : null;
}

/**
 * prosemirror-tables' `fixTables` for the tables that `transactions`, which took `before` to
 * `state`'s document, changed (`eachTableOfChangedDescendants`, its walk), each repaired by its
 * `fixTable` with the rows the edit made shorter (`keptFrom`): those keep prosemirror-tables'
 * placement, and every other short row takes its missing cells at its end. An Undo or a Redo,
 * read off each transaction or off the transaction it was appended to, made no row shorter.
 * `fixTable` asks only about a row that misses cells (`wasCut`), so only such a row is traced back
 * to `before`, and the map back is made at the first such question.
 */
function repairChangedTables(
  transactions: readonly Transaction[],
  before: ProseMirrorNode,
  state: EditorState
): Transaction | undefined {
  if (before === state.doc) return undefined;
  const undoesOrRedoes = transactions.some((transaction) => {
    const root: Transaction = transaction.getMeta("appendedTransaction") ?? transaction;
    const sync = root.getMeta(ySyncPluginKey) as { isUndoRedoOperation?: boolean } | undefined;
    return isHistoryTransaction(root) || sync?.isUndoRedoOperation === true;
  });
  let back: Mapping | undefined;
  let tr: Transaction | undefined;
  eachTableOfChangedDescendants(before, state.doc, 0, (table, pos) => {
    if (TableMap.get(table).problems === null) return true;
    const rowStarts: number[] = [];
    for (let index = 0, at = pos + 1; index < table.childCount; index++) {
      rowStarts.push(at);
      at += table.child(index).nodeSize;
    }
    tr = __fixTable(state, table, pos, tr, (index) => {
      if (undoesOrRedoes) return false;
      back ??= mappingBack(transactions);
      const row = table.child(index);
      // A table's header row has one place, its first. Where the edit kept neither token of that
      // row but kept the table and left an empty header, ProseMirror's fitting restored it after
      // deleting the old header. A nonempty row brought in whole has no old row.
      const old =
        keptFrom(row, rowStarts[index], back, before, "row") ??
        (index === 0 && row.childCount === 0
          ? (keptFrom(table, pos, back, before, "table")?.firstChild ?? null)
          : null);
      return old !== null && old.childCount > row.childCount;
    });
    return true;
  });
  return tr;
}

/** What prosemirror-tables' `TableMap` holds for a slot of the table's grid that no cell fills,
 *  and what `TableMap.nextCell` answers where the next slot is one: the offset of the table's
 *  first row, which is no cell's, since each cell starts inside its row. */
const MISSING_SLOT = 0;

type Axis = "horiz" | "vert";
/** Towards the table's end (1: right or down) or its start (-1: left or up). */
type Direction = 1 | -1;

/** The slot next to the cell at `$cell`, along `axis` in the direction `dir`, as
 *  `TableMap.nextCell` answers it: a cell's offset in its table, `MISSING_SLOT`, or null at the
 *  table's edge. */
function nextSlot($cell: ResolvedPos, axis: Axis, dir: Direction): number | null {
  return TableMap.get($cell.node(-1)).nextCell($cell.pos - $cell.start(-1), axis, dir);
}

/** The position before the cell whose edge the head of `view`'s text selection stands at, along
 *  `axis` in the direction `dir`, or null where it stands short of that edge or in no cell. A
 *  copy of prosemirror-tables' `atEndOfCell` (src/input.ts), which it does not export. */
function cellAtEdge(view: EditorView, axis: Axis, dir: Direction): number | null {
  const { selection } = view.state;
  if (!(selection instanceof TextSelection)) return null;
  const { $head } = selection;
  for (let depth = $head.depth - 1; depth >= 0; depth--) {
    const parent = $head.node(depth);
    const index = dir < 0 ? $head.index(depth) : $head.indexAfter(depth);
    if (index !== (dir < 0 ? 0 : parent.childCount)) return null;
    const role = parent.type.spec.tableRole;
    if (role === "cell" || role === "header_cell") {
      const towards = axis === "vert" ? (dir > 0 ? "down" : "up") : dir > 0 ? "right" : "left";
      return view.endOfTextblock(towards) ? $head.before(depth) : null;
    }
  }
  return null;
}

/**
 * A plain vertical arrow where prosemirror-tables' `arrow` would take a missing slot: a caret at
 * its cell's edge in the direction `dir`, with a missing slot next. `arrow` resolves the
 * `MISSING_SLOT` that `TableMap.nextCell` answers as a position, the table's start, so ArrowDown
 * from a header cell of a header-only table puts the caret at the start of the table's first cell.
 * Here the caret leaves the table in the arrow's direction, for the nearest place past the table
 * that holds a selection, as `arrow` leaves it at the table's edge. Where the document holds
 * nothing past the table the caret stays: `arrow`'s `Selection.near` would then turn back into
 * the table, to the end of its last cell or the start of its first, another cell than the
 * reader's. `arrow` reads a slot nowhere else: it moves a caret left or right by a position, and
 * collapses a cell selection into its head cell.
 */
function caretPastAMissingSlot(dir: Direction): Command {
  return (state, dispatch, view) => {
    if (view === undefined || !state.selection.empty) return false;
    const cell = cellAtEdge(view, "vert", dir);
    if (cell === null) return false;
    const $cell = state.doc.resolve(cell);
    if (nextSlot($cell, "vert", dir) !== MISSING_SLOT) return false;
    const $past = state.doc.resolve(dir > 0 ? $cell.after(-1) : $cell.before(-1));
    const past = Selection.findFrom($past, dir);
    // ProseMirror's own transaction flag: it shows the caret the reader's arrow key just moved,
    // as prosemirror-tables' `arrow` does, not the page's saved place.
    if (past !== null && dispatch) dispatch(state.tr.setSelection(past).scrollIntoView());
    return true;
  };
}

/**
 * Shift with an arrow where prosemirror-tables' `shiftArrow` would take a missing slot: a cell
 * selection, or a text selection whose head stands at its cell's edge along `axis` in the
 * direction `dir`, that the arrow would extend to a missing slot. `shiftArrow` takes the
 * `MISSING_SLOT` next to the head cell for the new head cell, and the cell selection it builds
 * then holds the table's whole first row as one cell, which a typed character replaces. A
 * selection it extends to a real cell holds only real cells, since the patched
 * `TableMap.cellsInRect` names no missing slot (the module's header says so). Here a cell
 * selection stays as it is, ending at its last cell, and the text selection becomes the
 * selection of its cell, the one `shiftArrow` extends from.
 */
function cellSelectionPastAMissingSlot(axis: Axis, dir: Direction): Command {
  return (state, dispatch, view) => {
    if (view === undefined) return false;
    const { selection } = state;
    let cells: CellSelection;
    if (selection instanceof CellSelection) {
      cells = selection;
    } else {
      const cell = cellAtEdge(view, axis, dir);
      if (cell === null) return false;
      cells = new CellSelection(state.doc.resolve(cell));
    }
    if (nextSlot(cells.$headCell, axis, dir) !== MISSING_SLOT) return false;
    // ProseMirror's own transaction flag: it shows the cell the reader's Shift+arrow just
    // selected, as prosemirror-tables' `shiftArrow` does, not the page's saved place.
    if (cells !== selection && dispatch) dispatch(state.tr.setSelection(cells).scrollIntoView());
    return true;
  };
}

/** Answers each arrow that prosemirror-tables would move to a missing slot, which is every
 *  binding of its keymap that reads the next slot (`arrow` on the vertical axis,
 *  `shiftArrow` on both), and no other key: any other arrow is `tableEditing`'s own. The bindings
 *  are read as prosemirror-tables' own are, by prosemirror-keymap's `keydownHandler`, so an arrow
 *  with Mod or Alt held is none of them. */
const missingSlotArrows = keydownHandler({
  ArrowUp: caretPastAMissingSlot(-1),
  ArrowDown: caretPastAMissingSlot(1),
  "Shift-ArrowLeft": cellSelectionPastAMissingSlot("horiz", -1),
  "Shift-ArrowRight": cellSelectionPastAMissingSlot("horiz", 1),
  "Shift-ArrowUp": cellSelectionPastAMissingSlot("vert", -1),
  "Shift-ArrowDown": cellSelectionPastAMissingSlot("vert", 1),
});

/** Whether `tableEditing` lets a whole table stay node-selected, as `@milkdown/preset-gfm`'s
 *  `tableEditingPlugin` registers it. */
const ALLOW_TABLE_NODE_SELECTION = true;

/** `tableEditing({ allowTableNodeSelection: true })` with its key, state and props, whose
 *  `appendTransaction` does nothing after a load, or after another writer's change where each table
 *  the change changed (`eachChangedTable`) lacks nothing but cells (`waitsForAnEdit`), and
 *  otherwise does what `tableEditing`'s own does with the repair told which rows the edit cut
 *  (`repairChangedTables`), and whose `handleKeyDown` offers each key to `missingSlotArrows` first,
 *  so that a key it answers reaches neither prosemirror-tables nor the browser. */
export const proofTableEditingPlugin = $prose(() => {
  const tables = tableEditing({ allowTableNodeSelection: ALLOW_TABLE_NODE_SELECTION });
  const keyDown = tables.spec.props?.handleKeyDown;
  return new Plugin({
    ...tables.spec,
    props: {
      ...tables.spec.props,
      handleKeyDown(view, event) {
        if (missingSlotArrows(view, event)) return true;
        return keyDown?.call(this, view, event);
      },
    },
    appendTransaction(transactions, oldState, newState) {
      if (waitsForAnEdit(transactions, oldState.doc, newState.doc)) return null;
      return __normalizeSelection(
        newState,
        repairChangedTables(transactions, oldState.doc, newState),
        ALLOW_TABLE_NODE_SELECTION
      );
    },
  });
});
