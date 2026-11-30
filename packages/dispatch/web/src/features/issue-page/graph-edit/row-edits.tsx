import type { QueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { bgTransparent, pageWordsText } from "../../../theme/classes";
import { ConfirmDialog } from "../../project/ConfirmDialog";
import type { TreeNode } from "../issue-tree";
import type { LensAct } from "../lenses/LensMenu";
import { NEW_ROW_FIELD_ATTRIBUTE } from "../node-caret";
import { ANSWER_LINES, CONTROL_LABELS } from "../page-words";
import type { DrawnRow } from "../tree-fold";
import { readNextTreePage, type TreeAnswer } from "../tree-read/tree-read";
import {
  drawnPlanningOf,
  drawnRead,
  type NewEntry,
  type NodeWritesIssue,
  useDeleteCountMoved,
  useNodeActs,
} from "./node-writes";
import {
  type NewPlace,
  type NewVerdict,
  type PlaceLine,
  type Placement,
  type PlacementRow,
  placementOf,
  type RetypeAttributes,
  type RetypeKind,
} from "./placement";

/**
 * What the rows of Graph's outline share for the node menu of the focused row
 * (`graph-edit/RowMenu.tsx`, this part's R1 to R8): the issue the writes are for, the delete's
 * confirm, which outlives the menu and the row's focus, and the outline's way of taking the reader
 * to a row. `TreeRows.tsx` makes them (`useRowEdits`) in Graph alone, where the Lens act leaves
 * the row for the menu; Conversation and every filter draw their rows as today, with no menu.
 */

/** One open delete confirm's hold on where its row stands in the outline (`RowReveal.deleting`),
 *  so the outline can move the focus to the nearest surviving row once the delete takes the row
 *  out of the drawing at the confirm's press (this issue's R1), whether a read drops the row
 *  before the confirm closes or the press does after. */
export interface RowDelete {
  /** The confirm closed on a cancel: drop the hold and move no focus. */
  readonly cancel: () => void;
  /** The confirm's Delete was pressed, in the press's own task, before the render that cuts its
   *  rows: from that render on, the outline holds the focus on the row the cut hands it to, so the
   *  rows going and that focus are drawn in one commit (this issue's R1). */
  readonly cutting: () => void;
  /** The confirm's Delete was pressed, and the render that closed the confirm has committed, its
   *  dialog's focus given back: move the focus to the nearest surviving row now where the row is
   *  out of the drawing already, or as soon as it leaves. */
  readonly gone: () => void;
}

/** The reader taken to a row of the outline (`IssueTree.tsx`'s, `useRowReveal`). */
export interface RowReveal {
  /** Once the outline draws the node `id` (`TreeNode.id`) under a row read as one of `parents` -
   *  the read ids that name the row of the node a taken move put it under (`placement.ts`'
   *  `rowReadIds`) - unfolds every branch above that node's own row, a folded new parent among
   *  them, and gives the row the focus; until then, and unless the reader acts first, it waits for
   *  the tree that draws it (R4). */
  readonly moved: (id: string, parents: readonly string[]) => void;
  /** Keeps the focus the reader holds on a row of the node of read id `node` on the node's own
   *  row, after a write of it that was refused or dropped: each time the outline draws that row
   *  under another key - back at its held place at the refusal of a move drawn at its new place,
   *  then where the server holds it once a read answers - it takes the focus there, unfolding what
   *  stands above it, until the reader acts; a read that lacks the node leaves the focus to the
   *  outline's drop rule (R8). Nothing where the focus is on no row of the node. */
  readonly kept: (node: string) => void;
  /** Begins tracking the focused row of the node of read id `node` while its delete confirm is
   *  open, so `RowDelete.gone` still knows where the row stood if a read drops or redraws the tree
   *  before the confirm closes (R6, R8). */
  readonly deleting: (node: string) => RowDelete | undefined;
  /** Takes the reader to the row of the node of read id `node` wherever it stands, as the
   *  outline's keys do: the row a refusal's line names (R8). */
  readonly toRow: (node: string) => void;
}

/**
 * What the issue's room editor gives the node menu and the editor's keys (this part's
 * R3 and R5, through part Y's room; `IssueTree.tsx` gives Graph's, `new-row-editing.ts`): the
 * entries that write in the room, and what the menu's verdicts read of it. Where none is given
 * (`OutlineEdits.editor`), New row below, New row under and Retype are grey on a row that takes
 * them, with `ANSWER_LINES.grey_no_editor`, and the menu writes nothing for them; so is Retype
 * where the editor gives no `retype`.
 */
export interface RowEditor {
  /** The kinds the editor's schema for the node's fragment lets it make (R5, `placement.ts`'
   *  `kinds`); each of the four where it gives none. */
  readonly kinds?: readonly RetypeKind[];
  /** Whether the node of read id `node` is a new row the reader made that no `PATCH` has placed
   *  yet (R3, `placement.ts`' `unplaced`). */
  readonly unplaced?: (node: string) => boolean;
  /** The read id the menu and the keys name the node of the row `id` (`TreeNode.id`) by, where
   *  the node carries none: a new row the read does not hold yet (R3). */
  readonly readIdOf?: (id: string) => string | undefined;
  /** Graph's held read as the verdicts read it: with a node for each new row it does not hold
   *  yet (R3). */
  readonly held?: (answer: TreeAnswer) => TreeAnswer;
  /** The line the row of `node` draws as a new row (R3): that it stands after the spec's blocks,
   *  or that its block is saved and not yet placed; and the line of a row a new row was made
   *  from whose room never opened (R2). Undefined for every other row. */
  readonly lineOf?: (node: TreeNode) => string | undefined;
  /** Makes again, with the words the reader typed in its field, the new row made from the row of
   *  `node` whose room never opened (R2, R3), which that row's line is a press of; undefined for
   *  every other row. */
  readonly rowAgain?: (node: TreeNode) => (() => void) | undefined;
  /** Tells `listener` at each change of what `lineOf`, `rowAgain` and `unplaced` answer, and
   *  answers the call that stops it: the editor is one object while the outline draws the same
   *  issue, and so is each row's `RowEdit`, so a row whose card is not drawn again draws its line
   *  and its menu anew as they change (`RowMenu.tsx`' `RowEditLine` and `RowMenu`). Undefined
   *  where none of them changes. */
  readonly subscribe?: (listener: () => void) => () => void;
  /** What a new row's field draws and does, where the row of a node draws one (R3,
   *  `NewRowFieldActs`); undefined outside Graph. */
  readonly field?: NewRowFieldActs;
  /** Draws a new row that `entry` makes at `place`, from the row of read id `node`, with the
   *  caret in it (R3), and the line `line` where the new row stands after the spec's blocks. The
   *  row opens with `words` where it is made with some: what Enter in a field left after its
   *  caret, or what the reader typed in a row made again (R2). */
  readonly newRow: (
    node: string,
    entry: NewEntry,
    place: NewPlace,
    line: PlaceLine | undefined,
    words?: string
  ) => void;
  /** Gives the block of read id `node` the kind `kind` in the room, with the attributes that keep
   *  it where it stands, in the editing of the node's own row, which it opens where no caret is
   *  in the node (R5). */
  readonly retype?: (node: string, kind: RetypeKind, attributes: RetypeAttributes) => void;
}

/** What the field of a new row does (R3, `new-row-editing.ts` keeps them): `of` answers what the
 *  row of `node` draws as its field, and nothing for every other row; `hold` gives the field's
 *  element to the row, and `null` as it goes; `typed` notes the words the reader has typed there
 *  and where their caret stands in them; `key` answers the outline's keys in the field, which act
 *  at once; and `composing` tells it that an input method's composition is open in the field or
 *  has ended. */
export interface NewRowFieldActs {
  readonly of: (node: TreeNode) => NewRowFieldDraw | undefined;
  readonly hold: (blockId: string, element: HTMLTextAreaElement | null) => void;
  readonly typed: (blockId: string, words: string, caret: number) => void;
  readonly key: (blockId: string, event: KeyboardEvent) => void;
  readonly composing: (blockId: string, open: boolean) => void;
}

/** The field one row draws (`NewRowFieldActs.of`): the block id of the new row, which names the
 *  field, and the words it opens with - none, or the words of a row made again or of what Enter
 *  left after the caret. */
export interface NewRowFieldDraw {
  readonly blockId: string;
  readonly words: string;
}

/**
 * The field a new row draws while the editor of the issue's room is still being made (R3): a
 * plain field in the row's words, styled as the row's text, with the caret in it from the pick,
 * so the reader types at once. The row's editing is open all the while - the pick opened the
 * room - and the editor made of it takes the field's words and the caret's offset in them in one
 * render (`useNodeEditing.ts`' `handOver`), after which the row draws this no more. The outline's
 * keys act in it at once and are held from the editor (`NewRowFieldActs.key`); every other key is
 * the field's own typing. Nothing is drawn for a row that draws no field, outside Graph among
 * them.
 */
export function NewRowField({ edit, node }: { edit: RowEdit; node: TreeNode }): ReactNode {
  const acts = edit.outline.editor?.field;
  const drawn = acts?.of(node);
  const blockId = drawn?.blockId;
  const hold = useCallback(
    (element: HTMLTextAreaElement | null) => {
      if (acts !== undefined && blockId !== undefined) acts.hold(blockId, element);
    },
    [acts, blockId]
  );
  if (acts === undefined || drawn === undefined || blockId === undefined) return null;
  return (
    <textarea
      aria-label={CONTROL_LABELS.new_row_field}
      // The field shows the row's own words and nothing of its own, so its fill is the row's:
      // `graph-new-row-field` in `DISPATCH_WRITING_BOXES` says why it takes no picker.
      className={`block w-full resize-none border-0 ${bgTransparent} p-0 text-[15px] leading-6 outline-none [field-sizing:content] ${pageWordsText}`}
      defaultValue={drawn.words}
      onCompositionEnd={() => acts.composing(blockId, false)}
      onCompositionStart={() => acts.composing(blockId, true)}
      onInput={(event) =>
        acts.typed(
          blockId,
          event.currentTarget.value,
          event.currentTarget.selectionStart ?? event.currentTarget.value.length
        )
      }
      onKeyDown={(event) => acts.key(blockId, event.nativeEvent)}
      ref={hold}
      rows={1}
      {...{ [NEW_ROW_FIELD_ATTRIBUTE]: "" }}
    />
  );
}

/** What every row of Graph's outline shares for its menu. */
export interface OutlineEdits {
  /** The issue the writes are for, as `useNodeWrites` takes it. */
  readonly issue: NodeWritesIssue;
  /** Opens the delete's confirm for the node of read id `node`, naming `count` (R6). */
  readonly confirmDelete: (node: string, count: number) => void;
  /** The issue's room editor the menu writes in (`RowEditor`), where the outline gives one. */
  readonly editor: RowEditor | undefined;
  /** The outline's way of taking the reader to a row; undefined for rows drawn with no outline
   *  around them. */
  readonly reveal: RowReveal | undefined;
}

/** The node menu of one row of Graph: what its outline shares, and which of the node's rows it
 *  is (`placement.ts`' `PlacementRow`): its own, or a second row under a node it serves. */
export interface RowEdit {
  readonly outline: OutlineEdits;
  readonly row: PlacementRow;
}

/** One row of the outline that stands for a node. */
export type NodeDrawnRow = Extract<DrawnRow, { kind: "node" }>;

/** No read id: the rows' read ids outside Graph, which no row reads. */
const NO_READ_IDS: ReadonlyMap<string, string> = new Map();

/** The data attribute that marks the dialog the outline draws over the page in a portal of its
 *  own tree - the delete's confirm - which the tree reads the focus going into as its own
 *  (`IssueTree.tsx`'s `useReleaseFocus`). */
export const OUTLINE_DIALOG_ATTRIBUTE = "data-outline-dialog";

const OUTLINE_DIALOG_MARK = { [OUTLINE_DIALOG_ATTRIBUTE]: "" } as const;

/** The read id of each node `rows` draw, by its `TreeNode.id`: the node a second row stands
 *  under, and the node the outline is zoomed to, are named by it. */
export function readIdsOf(rows: readonly DrawnRow[]): ReadonlyMap<string, string> {
  const readIds = new Map<string, string>();
  for (const row of rows) {
    if (row.kind === "node" && row.node.readId !== undefined) {
      readIds.set(row.node.id, row.node.readId);
    }
  }
  return readIds;
}

/** The read id the verdicts name the node the outline is zoomed to by (`zoomRoot`, its
 *  `TreeNode.id`), from the rows' read ids (`readIdsOf`); undefined where it is zoomed to none. */
export function zoomReadOf(
  readIds: ReadonlyMap<string, string>,
  zoomRoot: string | undefined
): string | undefined {
  return zoomRoot === undefined ? undefined : readIds.get(zoomRoot);
}

/** The issue `key` Graph's rows write for, as `useNodeWrites` takes it: whether it is closed by
 *  the outline's own rule (`isClosed`, its `closed_at`), which refuses the writes a row offers
 *  on a closed issue alone, and the read id of the node the outline is zoomed to (`zoomReadOf`). */
export function writesIssueOf(
  key: string,
  isClosed: boolean,
  zoomRead: string | undefined
): NodeWritesIssue {
  return {
    closed: isClosed,
    key,
    ...(zoomRead === undefined ? {} : { zoomRoot: zoomRead }),
  };
}

/** Which of its node's rows `row` is, as the verdicts take it (`PlacementRow`): a second row of a
 *  node stands under a node it serves (part T), which the verdicts name by its read id
 *  (`readIds`); a node drawn once is drawn on its own row. */
export function placementRowOf(
  row: NodeDrawnRow,
  readIds: ReadonlyMap<string, string>
): PlacementRow {
  const above = row.trail.at(-1);
  return !row.node.transcluded || above === undefined
    ? "own"
    : { under: readIds.get(above) ?? above };
}

/** The read ids of each drawn read's nodes, made once for each read (`editingRead`): every row of
 *  Graph asks whether the read holds its node on each draw of the outline. */
const heldIds = new WeakMap<TreeAnswer, ReadonlySet<string>>();

/**
 * Graph's read of the outline's issue as the page draws it and the verdicts read it - with each
 * change pressed and not answered yet drawn over it (`node-writes.ts`' `drawnRead`), and a node
 * for each new row it does not hold yet (`RowEditor.held`) - where it is of a converted issue and
 * holds the node of read id `readId`; undefined anywhere else, where the node menu holds Lens
 * alone and the editor's keys take nothing.
 */
export function editingRead(
  client: QueryClient,
  outline: Pick<OutlineEdits, "editor" | "issue">,
  readId: string
): TreeAnswer | undefined {
  return editingOf(drawnRead(client, outline.issue.key), outline, readId);
}

/** `read`, Graph's drawn read of the outline's issue, as `editingRead` answers it. */
function editingOf(
  read: TreeAnswer | undefined,
  outline: Pick<OutlineEdits, "editor" | "issue">,
  readId: string
): TreeAnswer | undefined {
  const held = read === undefined ? undefined : (outline.editor?.held?.(read) ?? read);
  if (held?.converted !== true) return undefined;
  let ids = heldIds.get(held);
  if (ids === undefined) {
    ids = new Set((held.nodes ?? []).map((node) => node.id));
    heldIds.set(held, ids);
  }
  return ids.has(readId) ? held : undefined;
}

/** What a node's verdicts are asked for (`verdictsFor`): its read id, the row it is asked from,
 *  the kinds Retype offers where the asker gives them (all four where it gives none), and whether
 *  it is a new row no `PATCH` has placed yet (`RowEditor.unplaced`). */
export interface VerdictsAsk {
  readonly node: string;
  readonly row: PlacementRow;
  readonly kinds?: readonly RetypeKind[];
  readonly unplaced: boolean;
}

/** Each entry's verdict for the node `ask` names (`placementOf`), from the node's planning on the
 *  read the page draws (`node-writes.ts`' `drawnPlanningOf`), the read a move's press plans its
 *  drawing on, as the outline's editor holds it (`editingOf`); undefined where that read is of no
 *  converted issue or does not hold the node. The node menu and the editor's keys read the
 *  verdicts so, and a move pressed before the one before it answers is judged from where that
 *  one is drawn. */
export function verdictsFor(
  client: QueryClient,
  outline: Pick<OutlineEdits, "editor" | "issue">,
  ask: VerdictsAsk
): { readonly held: TreeAnswer; readonly verdicts: Placement } | undefined {
  const planning = drawnPlanningOf(client, outline.issue.key, ask.node);
  if (planning === undefined) return undefined;
  const held = editingOf(planning.held, outline, ask.node);
  if (held === undefined) return undefined;
  const verdicts = placementOf({
    ...planning,
    closed: outline.issue.closed,
    held,
    kinds: ask.kinds,
    node: ask.node,
    row: ask.row,
    unplaced: ask.unplaced,
    zoomRoot: outline.issue.zoomRoot,
  });
  return { held, verdicts };
}

/**
 * Makes the new row `entry` gives the node of read id `node` through `editor` (R3,
 * `RowEditor.newRow`), at the place its verdict names (`verdictOf`, asked now): where that place
 * may stand on a page of the outline read of `key` the page has not read (`read_next`), that
 * page is read first, and the verdict is asked again from the read that holds it. A page that is
 * refused makes no row.
 */
export async function placeNewRow(
  client: QueryClient,
  key: string,
  editor: RowEditor,
  node: string,
  entry: NewEntry,
  verdictOf: () => NewVerdict | undefined,
  words?: string
): Promise<void> {
  let verdict = verdictOf();
  while (verdict?.kind === "read_next") {
    await readNextTreePage(client, key, "graph");
    verdict = verdictOf();
  }
  if (verdict?.kind === "new") editor.newRow(node, entry, verdict.place, verdict.line, words);
}

/** The unit a delete's count names its rows by (R6): one row, or rows. */
export function rowsUnit(count: number): string {
  return count === 1 ? CONTROL_LABELS.delete_row : CONTROL_LABELS.delete_rows;
}

/** A delete the reader picked, which its confirm names: the node's read id and the count the dry
 *  run answered, or the count a `409 DELETE_COUNT_MOVED` answered since. Each pick is a new one,
 *  and so is each count the server moved it to, and its confirm is drawn anew. */
interface DeleteAsk {
  readonly id: number;
  readonly hold: RowDelete | undefined;
  readonly node: string;
  readonly count: number;
}

/**
 * The node menus of the rows `TreeRows.tsx` draws (`act`, its `useLensAct`, says where): in Graph,
 * each row's `RowEdit`, and the delete's confirm while one is open; anywhere else, no row's and
 * none. `zoomRoot` is the id of the node the outline is zoomed to (`TreeNode.id`), whose read id
 * the verdicts read; `reveal` is the outline's (`IssueTree.tsx`), and `editor` the room editor it
 * gives its rows (`RowEditor`).
 */
export function useRowEdits({
  act,
  editor,
  isClosed,
  reveal,
  rows,
  zoomRoot,
}: {
  readonly act: LensAct | undefined;
  readonly editor: RowEditor | undefined;
  readonly isClosed: boolean;
  readonly reveal: RowReveal | undefined;
  readonly rows: readonly DrawnRow[];
  readonly zoomRoot: string | undefined;
}): { readonly confirm: ReactNode; readonly editOf: (row: NodeDrawnRow) => RowEdit | undefined } {
  const key = act?.outline === "graph" ? act.issueKey : undefined;
  const [asked, setAsked] = useState<DeleteAsk | undefined>(undefined);
  const asks = useRef(0);
  const confirmDelete = useCallback(
    (node: string, count: number) => {
      asks.current += 1;
      const hold = reveal?.deleting(node);
      setAsked({ count, hold, id: asks.current, node });
    },
    [reveal]
  );
  // A delete the server refused with the count it takes now (`409 DELETE_COUNT_MOVED`): the
  // confirm opens again with that count here, in the render that draws the rows the refusal
  // draws again, so one commit draws them and it (this issue's R1). Each refusal of the issue
  // drawn now is opened once, by its number; one told before this outline drew that issue is
  // none of its own.
  const moved = useDeleteCountMoved(key);
  const opened = useRef({ issue: key, seq: moved?.seq ?? 0 });
  const before = opened.current;
  opened.current = { issue: key, seq: moved?.seq ?? 0 };
  if (moved !== undefined && before.issue === key && before.seq !== moved.seq) {
    confirmDelete(moved.node, moved.count);
  }
  // The hold of the confirm whose Delete was pressed: told of the press at once (`cutting`), so
  // the outline holds the focus on the row the cut hands it to from the render that cuts its rows,
  // and told again in the effect of the commit that closes the confirm (`gone`), which moves the
  // focus there - the dialog gives the focus back as that commit unmounts it, so the hold reads
  // the focus and the rows as that commit left them.
  const going = useRef<RowDelete | undefined>(undefined);
  const done = useCallback((ask: DeleteAsk, confirmed: boolean) => {
    if (confirmed) {
      going.current = ask.hold;
      ask.hold?.cutting();
    }
    setAsked((held) => (held === ask ? undefined : held));
  }, []);
  useEffect(() => {
    if (asked !== undefined) return;
    const hold = going.current;
    going.current = undefined;
    hold?.gone();
  }, [asked]);
  // The rows' read ids (`readIdsOf`), read in Graph alone.
  const readIds = useMemo(() => (key === undefined ? NO_READ_IDS : readIdsOf(rows)), [key, rows]);
  const zoomRead = zoomReadOf(readIds, zoomRoot);
  const outline = useMemo(
    () =>
      key === undefined
        ? undefined
        : { confirmDelete, editor, issue: writesIssueOf(key, isClosed, zoomRead), reveal },
    [confirmDelete, editor, isClosed, key, reveal, zoomRead]
  );
  const own = useMemo(
    () => (outline === undefined ? undefined : { outline, row: "own" as const }),
    [outline]
  );
  // The `RowEdit` of each second row of a node, by the read id of the node it stands under
  // (`placementRowOf`), made once while the outline's own data stands, as `own` is made once for
  // every row of a node drawn on its own row: every row reads its `edit` on each draw, and one
  // made again at each draw would draw the row again for nothing. An outline's data made anew
  // makes each of them anew, at the first draw that asks for it.
  const seconds = useRef(new Map<string, RowEdit>());
  const editOf = (row: NodeDrawnRow): RowEdit | undefined => {
    if (outline === undefined) return undefined;
    const placement = placementRowOf(row, readIds);
    if (placement === "own") return own;
    const held = seconds.current.get(placement.under);
    if (held?.outline === outline) return held;
    const made = { outline, row: placement };
    seconds.current.set(placement.under, made);
    return made;
  };
  const confirm =
    outline === undefined || asked === undefined ? null : (
      <DeleteConfirm ask={asked} issue={outline.issue} key={asked.id} onDone={done} />
    );
  return { confirm, editOf };
}

/**
 * A counted delete's confirm, which closes at its Delete's press (this issue's R1): the press is
 * one render, which draws the confirm closed, the row out of the drawing and the outline's focus
 * on the row the cut hands it to together (`RowDelete.cutting`, told at the press). The press's
 * own handler sends the `DELETE` and draws the cut (`node-writes.ts`' `remove`) before it closes
 * the confirm, in the same batch of the page's state, so the request leaves before any render;
 * once that render has committed, its dialog having given the focus back, the outline's hold on
 * where the row stood (`RowDelete.gone`, told by `useRowEdits`) moves the focus to that row, and
 * draws no row again for it. The outcome comes once the confirm is gone, so the confirm reads
 * none of it: a `409
 * DELETE_COUNT_MOVED` draws the rows again and opens a confirm again with the server's count,
 * which the outline hears of in that same change (`node-writes.ts`' `tellCountMoved`) and the
 * reader confirms or cancels. A refusal draws the rows again with their line, and leaves the
 * focus where it is.
 */
function DeleteConfirm({
  ask,
  issue,
  onDone,
}: {
  ask: DeleteAsk;
  issue: NodeWritesIssue;
  onDone: (ask: DeleteAsk, confirmed: boolean) => void;
}): ReactNode {
  const writes = useNodeActs(issue);
  const closed = useRef(false);
  const close = (confirmed: boolean) => {
    closed.current = true;
    onDone(ask, confirmed);
  };
  const cancel = () => {
    ask.hold?.cancel();
    close(false);
  };
  const confirm = () => {
    if (closed.current) return;
    void writes.remove(ask.node, ask.count);
    close(true);
  };
  const unit = rowsUnit(ask.count);
  // The confirm stands over the page, but in the outline's React tree, where a press on it would
  // bubble to the outline's own press handling (`usePressFocus`) and put off the focus the confirm
  // gives back to the row as it closes: its presses stop at its root.
  return createPortal(
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing is made interactive here - the handler only keeps the dialog's own presses out of the outline's.
    <div {...OUTLINE_DIALOG_MARK} onMouseDown={(event) => event.stopPropagation()}>
      <ConfirmDialog
        body={`${ANSWER_LINES.confirm_takes} ${ask.count.toLocaleString()} ${unit}`}
        confirmLabel={CONTROL_LABELS.confirm_delete}
        onCancel={cancel}
        onConfirm={confirm}
        title={ANSWER_LINES.delete_confirm_title}
      />
    </div>,
    document.body
  );
}
