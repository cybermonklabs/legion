import { hashKey, notifyManager, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useSyncExternalStore } from "react";

import { api } from "../../../api/client";
import { subscribeFeedEvents } from "../../../api/feed-listeners";
import { holdOpenInRoom, letOwnWritesGo } from "../../../api/own-writes";
import type { Actor, DispatchEvent, DisplayTree } from "../../../api/types";
import type { TreeNode } from "../issue-tree";
import { editWords } from "../own-act";
import { ANSWER_LINES } from "../page-words";
import { outlineQuery, type TreeAnswer, type TreeAnswerNode } from "../tree-read/tree-read";
import {
  drawnPlanningOf,
  drawnRead,
  heldRead,
  type MoveOutcome,
  type MovePress,
  type NewEntry,
  nodeBusy,
  parentRefOf,
  placeNode,
  pressMove,
  serverRead,
  withNodeAt,
} from "./node-writes";
import { ownPathWhere } from "./own-path";
import { type PendingChange, subscribeIssueChanges, useIssueChanges } from "./pending-changes";
import {
  ITEM_BLOCK_KINDS,
  type MoveBody,
  markNewRow,
  type NewPlace,
  names,
  type Place,
  type PlaceLine,
  placementOf,
  placingOf,
  rowReadIds,
  standsAt,
} from "./placement";

/**
 * Graph's new rows (this part's R3, this issue's R1 to R3): a row New row below, New row under or
 * Enter at the end of a block made, drawn at once at the place `placement.ts` gave it, before the
 * room holds its block, and kept drawn there until the one `PATCH` that places its node is taken.
 *
 * A row is `drawn` until the reader's first character, which the row's editor writes into the
 * issue's own fragment as one paragraph under the block id the page chose for it
 * (`room-writes.ts`); nothing is stored before that, and a row left then is dropped
 * (`new-row-editing.ts`). From the first character it is `typed`, and waits for its node to hold a
 * `rank` and a `placement_seq`, which only a read gives. The page reads them with the tree read's
 * prose filter (`GET /api/v1/issues/{key}/tree?kind=prose`): the issue's own prose blocks with
 * their ancestors and context, each node with its rank where it holds one and its
 * `placement_seq`, and the documents whose index it owes. It sends that read as a plain request,
 * never as a query of the cache, so no event and no refresh reads it again (`readProse`). While a
 * row waits it sends one on each `artifact.version` of the issue's tree artifact, whoever wrote
 * the version - a settlement's version names the latest editor, or none of the readers - and on
 * each `artifact.indexed` that names that artifact, as the page's one live feed hears them
 * (`listen`, `api/feed-listeners.ts`), and one each 30 s of the page's clock, the period of the
 * block index's reconcile tick, for at most 2 minutes, while the last prose read - or Graph's held
 * read, before one answers - names that artifact among `owed_documents` (`readOwed`). It sends no
 * other tree read for its node: no read of Graph's outline and no next page. While a row waits it
 * holds that artifact open in the page's room as well (`listen`, `api/own-writes.ts`'
 * `holdOpenInRoom`), as a row editing a block of it does, so a version of it the reader wrote
 * through that room reads no page of the outline though the row's editor ended - the reader left
 * the row with Escape - before the room settled: the prose read is the one read of the outline
 * that version starts. The first prose read within those 2 minutes that holds the node so sends
 * the one `PATCH` to the row's place (`placingOf`) on the node's chain (`node-writes.ts`'
 * `placeNode`), with the node as the prose read gave it, which the page draws at that place from
 * then on, whether or not Graph's read holds it; the row is `placing` from then on. A taken answer
 * is written over Graph's read at the body's place, as a move's is (`node-writes.ts`'
 * `heldRead`), the node as the prose read gave it, and the row leaves this store once the held
 * read holds the node where the taken `PATCH` put it: at once where the answer is drawn so, else
 * at the first read of the outline after that which holds it there.
 * That place (`placement.ts`' `standsAt`) is, once an answer came, under the `parent` the answer
 * names, ranked, and nothing more: its `after` can name a sibling no read holds, a gone block the
 * server answers a null `after` with, or a named one gone since the body named it. Only where no
 * answer came is it the body's place. Nor does the answer's `placement_seq` tell the place, since
 * a `PATCH` that keeps the node under its parent is answered with the one it went under. Past the
 * 2 minutes the row is `waited`: no read and no `PATCH` goes for it, then or later, and it says
 * that the block is saved and not yet placed, drawn where it was until a read holds the node, and
 * then where the server keeps it.
 *
 * Until its placing goes, a new row takes Indent, Outdent, Move up and Move down (this issue's R1):
 * each is judged on the read the menu's verdicts read, the new rows drawn in it at their places
 * (`heldWithNewRows`), drawn at once where it puts the row (`NewRow.moved`), and kept with the row
 * (`queueNewRowMove`); once the placing is on the node's chain, each goes on that chain after it,
 * in press order (`node-writes.ts`' `pressMove`), drawn from then as any move is. A move pressed
 * once the placing went goes on that chain from its press. The row takes New row below, New row
 * under and Enter at the end of its text too: the new row made from it names it by its block id,
 * and sends its own placing once that row's placing and the moves pressed on it before are taken,
 * the block id named by the node's read id then (`waitsOnRow`). A refused placing draws the node
 * where the server keeps it, with the row's line, and takes out each move pressed on the row after
 * the placing (`node-writes.ts`' `refuse`); each new row made from it, or that names it, sends no
 * placing then, and is drawn where the server keeps its block, its words in the room already, with
 * the line that says its place was not sent (`unsent`). The outline hears of the refusal
 * (`subscribeRefusedPlacings`), which keeps the focus on the node.
 *
 * The rows, their timers, their listener of the feed and their watch of the cache are one client's,
 * as the node writes are (`node-writes.ts`), by issue: the outline of an issue holds that issue's
 * rows while it is drawn (`useNewRows`), and once no outline of it is drawn every row of it is let
 * go, each timer cleared and nothing more read. The records of the page's own change writes of the
 * issue (`api/own-writes.ts`) are kept while its rows are and go with them, so an event of one of
 * those writes reads as another's from then on (this issue's R6). No word of this file is a
 * literal: each line is `ANSWER_LINES`'.
 */

/** The period of the block index's reconcile tick (`docs/block_index.go`), at which the page
 *  sends the prose read while the read owes the tree artifact's index (R3). */
export const NEW_ROW_READ_MS = 30_000;

/** How long from its first character a new row's node is waited for (R3). */
export const NEW_ROW_WAIT_MS = 120_000;

/** The tree read's filter that answers the issue's own prose blocks, their ancestors and their
 *  context (`issueTreeQuery`'s `Kind`, `api/issue_tree_read.go`). */
const PROSE_KIND = "prose";

/** What a new row is made from: the entry that made it (Enter at the end is New row below), the
 *  block id the page chose for its block, the read id of the row it was made from and of the node
 *  it stands under (the issue's key for the issue), its place and its line (`placement.ts`), and
 *  the reader, its author. `parent` and `place.body` are the server's pointer, which the verdicts
 *  and the placing `PATCH` read; `under` and `place.after` are the place as the outline draws it:
 *  the id of the row it stands under (`TreeNode.id`), the parent of the own row of the node it was
 *  made from, or that row itself for New row under, and the read id of the row it stands right
 *  after there (`TreeNode.readId`). Neither need name a node the read places it by: an ask the
 *  asks read indexed from a block is drawn in that block's row, by the block's id in its document
 *  (`tree-nodes.ts`' `treeIdOfNode`), while that row's read id, and the parent a criterion under
 *  it names, is the ask's own id, and the block, which a place can name as the node it stands
 *  right after, is drawn in that row too (`placement.ts`' `rowReadIds`). A new row made from a new
 *  row not placed yet names that row by its block id. */
export interface NewRowAsk {
  readonly author?: Actor;
  readonly blockId: string;
  readonly entry: NewEntry;
  /** Whether the row draws a field of its own, with the caret in it, and takes the reader's
   *  typing there until the room's editor is made (R3, `new-row-editing.ts`): a row made where
   *  no row's editor is open. */
  readonly field?: true;
  readonly from: string;
  readonly line?: PlaceLine;
  readonly parent: string;
  readonly place: NewPlace;
  readonly under: string;
  /** The words the row opens with: what Enter in a field leaves after the caret for the row it
   *  makes, and what the reader typed in a row made again after the room did not open (R2);
   *  none for every other row. */
  readonly words?: string;
}

/** How far a new row has come (above): `unsent` for one made from a row whose placing was
 *  refused, whose own placing never goes. */
export type NewRowStage = "drawn" | "placing" | "typed" | "unsent" | "waited";

/** Where a new row is drawn after the moves pressed on it before its placing went, or where the
 *  server keeps the block of one whose placing is never sent: the body that puts it there, which
 *  the verdicts read, the read ids that name the row it stands under (`placement.ts`'
 *  `rowReadIds`), and those that name the row it stands right after there, null where it stands
 *  first. */
export interface NewRowMoved {
  readonly body: MoveBody;
  readonly under: readonly string[];
  readonly after: readonly string[] | null;
}

/** One new row, with its words as the reader last left them, the key of the row that draws it
 *  (`rowKeyOf`) once it is edited there, the read id of its node once its placing goes, and where
 *  the moves pressed on it before then draw it. */
export interface NewRow extends NewRowAsk {
  /** Where the reader's caret stands in the field's words, as its latest key left it (R3): where
   *  the field drawn again under another key, after a move, puts it back, and where the room's
   *  editor takes it. */
  readonly caret?: number;
  /** Whether Escape let the field's caret go with words in it (R3): the row stays drawn with
   *  those words, and the room writes its block when its editor is made. */
  readonly escaped?: true;
  readonly moved?: NewRowMoved;
  readonly node?: string;
  readonly rowKey?: string;
  readonly stage: NewRowStage;
  readonly words: string;
}

/** What the outline hears of a placing `PATCH` that was not taken: the node's read id and the
 *  row's block id. */
export type RefusedPlacing = (node: string, blockId: string) => void;

/** A move pressed on a new row before its placing went: what it carries to its press on the
 *  node's chain, the body it was drawn at, and how the hook that pressed it hears its end. */
interface QueuedMove {
  readonly press: MovePress;
  readonly body: MoveBody;
  readonly done: (outcome: MoveOutcome) => void;
}

/** The field a new row draws while the room's editor is still being made (R3), as the store
 *  holds it: the element the reader types in, and whether an input method's composition is open
 *  in it, which the hand-over to that editor waits for (`new-row-editing.ts`). */
export interface NewRowFieldHold {
  readonly element: HTMLTextAreaElement;
  composing: boolean;
}

/** A new row whose room never opened (R2, R3): what it was made from, with the words the reader
 *  typed in its field, and the key of the row the focus was on as it was made, so the line of the
 *  row it was made from makes it again with those words. */
export interface UnopenedNewRow {
  readonly ask: NewRowAsk;
  readonly origin: string | undefined;
}

/** The new rows of one issue and their wait. */
interface IssueRows {
  rows: readonly NewRow[];
  /** The page's clock at each typed row's first character, by block id, while its node is
   *  waited for. */
  readonly waits: Map<string, number>;
  /** Each waited row's 2 minutes, by block id. */
  readonly deadlines: Map<string, number>;
  /** The next 30 s read, while a row waits. */
  poll: number | undefined;
  /** The last prose read that answered (`readProse`), and how many were sent and which of them it
   *  answered, so an answer older than the one held is dropped. */
  prose: TreeAnswer | undefined;
  asked: number;
  answered: number;
  /** The end of the listener of the page's feed and of the hold of the tree artifact open in the
   *  page's room, while a row waits (`listen`). */
  unlisten: (() => void) | undefined;
  /** The moves pressed on each row before its placing went, by block id, in press order. */
  readonly queued: Map<string, readonly QueuedMove[]>;
  /** The read id of the node of each row whose placing went, by block id: what names it in the
   *  placing of a new row made from it. */
  readonly readIds: Map<string, string>;
  /** Each taken `PATCH`, by its row's block id: its body and the server's answer, null for a
   *  landing that gave none, until the held read holds the node where it put it (`letPlacedGo`). */
  readonly placed: Map<string, { readonly answer: Place | null; readonly body: Place }>;
  /** The watch of Graph's read in the cache and of the issue's changes, while a row waits or is
   *  placed. */
  unwatch: (() => void) | undefined;
  readonly refused: Set<RefusedPlacing>;
  /** The field each row that draws one holds (`NewRowFieldHold`), by block id. */
  readonly fields: Map<string, NewRowFieldHold>;
  /** Each new row whose room never opened (`UnopenedNewRow`), by the read id of the row it was
   *  made from, whose line makes it again (R2, R3). */
  readonly unopened: Map<string, UnopenedNewRow>;
  /** How many outlines of the issue hold its rows, and the let-go a last one leaving schedules. */
  holders: number;
  release: number | undefined;
}

interface NewRowsState {
  readonly issues: Map<string, IssueRows>;
  readonly listeners: Set<() => void>;
}

const states = new WeakMap<QueryClient, NewRowsState>();

const NO_ROWS: readonly NewRow[] = [];
const NO_MOVES: readonly QueuedMove[] = [];
const DROPPED = { status: "dropped" } as const;

function stateOf(client: QueryClient): NewRowsState {
  let state = states.get(client);
  if (state === undefined) {
    state = { issues: new Map(), listeners: new Set() };
    states.set(client, state);
  }
  return state;
}

function issueOf(client: QueryClient, issue: string): IssueRows {
  const { issues } = stateOf(client);
  let held = issues.get(issue);
  if (held === undefined) {
    held = {
      answered: 0,
      asked: 0,
      deadlines: new Map(),
      fields: new Map(),
      holders: 0,
      placed: new Map(),
      poll: undefined,
      prose: undefined,
      queued: new Map(),
      readIds: new Map(),
      refused: new Set(),
      release: undefined,
      rows: NO_ROWS,
      unlisten: undefined,
      unopened: new Map(),
      unwatch: undefined,
      waits: new Map(),
    };
    issues.set(issue, held);
  }
  return held;
}

function notify(client: QueryClient): void {
  for (const listener of [...stateOf(client).listeners]) listener();
}

/** Changes the row `blockId` of `issue` to what `change` answers, or drops it where it answers
 *  undefined, and tells each hook. Nothing where the issue holds no such row. */
function change(
  client: QueryClient,
  issue: string,
  blockId: string,
  next: (row: NewRow) => NewRow | undefined
): void {
  const held = stateOf(client).issues.get(issue);
  const at = held?.rows.findIndex((row) => row.blockId === blockId) ?? -1;
  const row = held?.rows[at];
  if (held === undefined || row === undefined) return;
  const changed = next(row);
  if (changed === row) return;
  const rows = [...held.rows];
  if (changed === undefined) rows.splice(at, 1);
  else rows[at] = changed;
  held.rows = rows;
  notify(client);
}

/** The new rows of `issue`, as the store holds them now. */
export function newRowsOf(client: QueryClient, issue: string): readonly NewRow[] {
  return stateOf(client).issues.get(issue)?.rows ?? NO_ROWS;
}

/** Tells `listener` at each change of the new rows `client` holds, of any issue, as
 *  `useNewRows` hears them; answers the call that stops it. What reads the store as it draws, and
 *  is not drawn again for each change of it, hears them so (`RowEditor.subscribe`). */
export function subscribeNewRows(client: QueryClient, listener: () => void): () => void {
  const { listeners } = stateOf(client);
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Draws a new row of `issue` (`drawn`): nothing is written for it yet. A row made with a field
 *  (`NewRowAsk.field`) opens it with the words the ask gives it. The row is drawn under the
 *  block id the page chose for it, which is the key of a row the drawing holds at one place
 *  (`rowKeyOf`), so the row holds that key from here and the editing it takes in the render that
 *  draws it names no new one (`new-row-editing.ts`); a drawing that holds it at more than one
 *  place names it by its place there (`nameNewRow`). */
export function drawNewRow(client: QueryClient, issue: string, ask: NewRowAsk): void {
  const held = issueOf(client, issue);
  held.rows = [
    ...held.rows,
    { ...ask, rowKey: ask.blockId, stage: "drawn", words: ask.words ?? "" },
  ];
  notify(client);
}

/** Holds the field `element` the row of the new row `blockId` of `issue` draws, or lets go of the
 *  one held with `null`: what the hand-over to the room's editor reads its words, its caret and
 *  its composition from (R3, `new-row-editing.ts`). */
export function holdNewRowField(
  client: QueryClient,
  issue: string,
  blockId: string,
  element: HTMLTextAreaElement | null
): void {
  const held = issueOf(client, issue);
  if (element === null) held.fields.delete(blockId);
  else held.fields.set(blockId, { composing: false, element });
}

/** The field the row of the new row `blockId` of `issue` holds (`holdNewRowField`); undefined
 *  where it draws none, or has not held it yet. */
export function newRowField(
  client: QueryClient,
  issue: string,
  blockId: string
): NewRowFieldHold | undefined {
  return stateOf(client).issues.get(issue)?.fields.get(blockId);
}

/** The words the reader has typed in the field of the new row `blockId` of `issue`, with their
 *  caret at `caret` (R3), kept with the row: what its block is written with when the room's
 *  editor is made, what the field drawn again after a move opens with, and what a row made again
 *  after the room did not open opens with. */
export function typeInNewRowField(
  client: QueryClient,
  issue: string,
  blockId: string,
  words: string,
  caret: number
): void {
  change(client, issue, blockId, (row) =>
    row.field === undefined || (row.words === words && row.caret === caret)
      ? row
      : { ...row, caret, words }
  );
}

/** Escape in a field with words (R3): its caret goes, and the row stays drawn with the words,
 *  which the room writes as its block when its editor is made. */
export function leaveNewRowField(client: QueryClient, issue: string, blockId: string): void {
  change(client, issue, blockId, (row) => (row.escaped === true ? row : { ...row, escaped: true }));
}

/** The room's editor has taken the field's words (R3), or the reader left the row: its row draws
 *  the field no more. */
export function closeNewRowField(client: QueryClient, issue: string, blockId: string): void {
  change(client, issue, blockId, (row) =>
    row.field === undefined ? row : { ...row, escaped: undefined, field: undefined }
  );
}

/** Keeps `row`, a new row whose room never opened (R2, R3), by the read id of the row it was made
 *  from, whose line says so and makes it again with the words the reader typed. The rows are told
 *  as a list, since what one of them draws has changed. */
export function keepUnopenedNewRow(client: QueryClient, issue: string, row: UnopenedNewRow): void {
  const held = issueOf(client, issue);
  held.unopened.set(row.ask.from, row);
  held.rows = [...held.rows];
  notify(client);
}

/** The new row whose room never opened that the row of read id `from` of `issue` was the one it
 *  was made from; undefined where none is kept for it. */
export function unopenedNewRow(
  client: QueryClient,
  issue: string,
  from: string
): UnopenedNewRow | undefined {
  return stateOf(client).issues.get(issue)?.unopened.get(from);
}

/** The line the row of read id `from` of `issue` draws where a new row made from it never got the
 *  room's editor (R2, R3); undefined where none is kept for it. */
export function unopenedNewRowLine(
  client: QueryClient,
  issue: string,
  from: string
): string | undefined {
  return stateOf(client).issues.get(issue)?.unopened.has(from) === true
    ? ANSWER_LINES.room_not_opened
    : undefined;
}

/** Lets go of the new row whose room never opened that was made from the row of read id `from`:
 *  its line goes with it. */
export function dropUnopenedNewRow(client: QueryClient, issue: string, from: string): void {
  const held = stateOf(client).issues.get(issue);
  if (held?.unopened.delete(from) !== true) return;
  held.rows = [...held.rows];
  notify(client);
}

/** Notes the key of the row that draws the new row `blockId` as its editing begins. */
export function nameNewRow(
  client: QueryClient,
  issue: string,
  blockId: string,
  rowKey: string
): void {
  change(client, issue, blockId, (row) => (row.rowKey === rowKey ? row : { ...row, rowKey }));
}

/** The new row `blockId`'s first character, `words`, is written in the room: it is `typed`, and
 *  its node is waited for from now, by the page's clock. */
export function typeNewRow(
  client: QueryClient,
  issue: string,
  blockId: string,
  words: string
): void {
  change(client, issue, blockId, (row) =>
    row.stage === "drawn" ? { ...row, stage: "typed", words } : row
  );
  if (newRowsOf(client, issue).find((row) => row.blockId === blockId)?.stage !== "typed") return;
  const held = issueOf(client, issue);
  held.waits.set(blockId, Date.now());
  held.deadlines.set(
    blockId,
    window.setTimeout(() => waitedOut(client, issue, blockId), NEW_ROW_WAIT_MS)
  );
  if (held.poll === undefined) {
    held.poll = window.setTimeout(() => readOwed(client, issue), NEW_ROW_READ_MS);
  }
  watchHeld(client, issue, held);
  listen(client, issue, held);
}

/** Watches Graph's read of `issue` where nothing watches it yet. Each answer of that read in the
 *  cache lets go each placed row whose node the held read holds placed (`letPlacedGo`). Each change
 *  of `issue`'s changes - a move or placing the server took, one dropped by a read of the server,
 *  or a change pressed or settled (`pending-changes.ts`' `subscribeChanges`) - does so too, and
 *  sends the placing of each row that waited for another row's placing and moves to be taken
 *  (`placeHeld`); a change of another issue's does nothing. */
function watchHeld(client: QueryClient, issue: string, held: IssueRows): void {
  if (held.unwatch !== undefined) return;
  const hash = hashKey(outlineQuery(issue, "graph").queryKey);
  const unwatchCache = client.getQueryCache().subscribe((event) => {
    if (
      event.type === "updated" &&
      event.action.type === "success" &&
      event.query.queryHash === hash
    ) {
      // Out of the cache's own notification, so a row it lets go leaves after the flush that
      // tells the outline of this read.
      queueMicrotask(() => letPlacedGo(client, issue));
    }
  });
  const unwatchChanges = subscribeIssueChanges(client, issue, () => {
    // Once the act that changed them has ended, so a chain it emptied is no longer busy.
    queueMicrotask(() => {
      letPlacedGo(client, issue);
      placeHeld(client, issue);
    });
  });
  held.unwatch = () => {
    unwatchCache();
    unwatchChanges();
  };
}

/** Ends the watch of Graph's read of `issue` where no row waits for its node or is placed. */
function unwatchIdle(held: IssueRows): void {
  if (held.waits.size > 0 || held.placed.size > 0) return;
  held.unwatch?.();
  held.unwatch = undefined;
}

/**
 * Hears the events the page's one live feed reads (`api/feed-listeners.ts`) for `issue` while one
 * of its rows waits for its node, and ends that once none does (this issue's R3): each
 * `artifact.version` of the issue's tree artifact, whoever wrote it, and each `artifact.indexed`
 * that names that artifact, sends the prose read (`readProse`), whatever the feed reads for them.
 * A gap in the feed is the feed's own: it refreshes everything after one it did not replay, and
 * the 30 s tick goes on (`readOwed`). For as long, the tree artifact is held open in the page's
 * room (`api/own-writes.ts`' `holdOpenInRoom`), where a read names it (`treeOf`): the row's editor
 * lets its own hold go as the reader leaves the row, before the room settles and the version of
 * the reader's words comes, which so reads no page of the outline.
 */
function listen(client: QueryClient, issue: string, held: IssueRows): void {
  if (held.waits.size === 0) {
    held.unlisten?.();
    held.unlisten = undefined;
    return;
  }
  if (held.unlisten !== undefined) return;
  const unsubscribe = subscribeFeedEvents(client, (event) => {
    if (event.type !== "artifact.version" && event.type !== "artifact.indexed") return;
    const tree = treeOf(client, issue, held);
    if (tree !== undefined && namesTree(event, tree)) readProse(client, issue);
  });
  const tree = treeOf(client, issue, held);
  const close = tree === undefined ? undefined : holdOpenInRoom(client, issue, tree);
  held.unlisten = () => {
    unsubscribe();
    close?.();
  };
}

/** The issue's tree artifact, as the last prose read of `held` names it, else Graph's read;
 *  undefined where neither does. */
function treeOf(client: QueryClient, issue: string, held: IssueRows): string | undefined {
  const tree = held.prose?.tree ?? serverRead(client, issue)?.tree;
  return typeof tree === "string" ? tree : undefined;
}

/** Whether `event` is a version of the artifact `tree` or an index that caught up on it: an
 *  `artifact.version` of it, or an `artifact.indexed` that names it. */
function namesTree(event: DispatchEvent, tree: string): boolean {
  if (event.type === "artifact.version") return event.payload.artifact_id === tree;
  return event.type === "artifact.indexed" && event.payload.artifact_ids.includes(tree);
}

/** The words the reader left in the new row the row `rowKey` draws, as their latest edit of its
 *  block left them: what the row draws while the read does not hold its node. */
export function noteNewRowWords(
  client: QueryClient,
  issue: string,
  rowKey: string,
  words: string
): void {
  const row = newRowsOf(client, issue).find((each) => each.rowKey === rowKey);
  if (row === undefined || row.stage === "drawn") return;
  change(client, issue, row.blockId, (each) => (each.words === words ? each : { ...each, words }));
}

/** Drops the new row `blockId`, its wait and the moves pressed on it. A new row made below it
 *  stands where it stood. */
export function dropNewRow(client: QueryClient, issue: string, blockId: string): void {
  const held = stateOf(client).issues.get(issue);
  if (held === undefined) return;
  const gone = held.rows.find((row) => row.blockId === blockId);
  stopWait(client, issue, held, blockId);
  dropQueued(held, blockId);
  change(client, issue, blockId, () => undefined);
  if (gone === undefined) return;
  for (const row of held.rows) {
    if (row.place.body.after !== blockId) continue;
    const body = { ...row.place.body, after: gone.place.body.after };
    change(client, issue, row.blockId, (each) => ({
      ...each,
      place: { after: gone.place.after, body },
    }));
  }
}

/** Has `listener` hear each placing `PATCH` of `issue` that was not taken, until the answer is
 *  called. */
export function subscribeRefusedPlacings(
  client: QueryClient,
  issue: string,
  listener: RefusedPlacing
): () => void {
  const { refused } = issueOf(client, issue);
  refused.add(listener);
  return () => {
    refused.delete(listener);
  };
}

/** Ends the wait of the row `blockId`, and the issue's reads, its listener of the feed and its
 *  hold of the room (`listen`), and its watch where no row is placed either (`unwatchIdle`), with
 *  the last wait. */
function stopWait(client: QueryClient, issue: string, held: IssueRows, blockId: string): void {
  window.clearTimeout(held.deadlines.get(blockId));
  held.deadlines.delete(blockId);
  held.waits.delete(blockId);
  if (held.waits.size > 0) return;
  window.clearTimeout(held.poll);
  held.poll = undefined;
  unwatchIdle(held);
  listen(client, issue, held);
}

/** Ends each move pressed on the row `blockId` before its placing went, dropped unsent. */
function dropQueued(held: IssueRows, blockId: string): void {
  const queued = held.queued.get(blockId) ?? NO_MOVES;
  held.queued.delete(blockId);
  for (const move of queued) move.done(DROPPED);
}

/** The 2 minutes of the row `blockId` are up: no read and no `PATCH` goes for it from now. */
function waitedOut(client: QueryClient, issue: string, blockId: string): void {
  const held = stateOf(client).issues.get(issue);
  if (held === undefined) return;
  stopWait(client, issue, held, blockId);
  dropQueued(held, blockId);
  change(client, issue, blockId, (row) =>
    row.stage === "typed" ? { ...row, stage: "waited" } : row
  );
}

/** Whether `answer` names its tree artifact among the documents whose index it owes. */
function owesTree(answer: TreeAnswer): boolean {
  const { tree } = answer;
  return (
    typeof tree === "string" &&
    (answer.owed_documents ?? []).some((owed) => owed.artifact_id === tree)
  );
}

/** One of the 30 s reads: the prose read of `issue` is sent where the last one, or Graph's held
 *  read before one answered, still owes the tree artifact's index and a typed row is within its 2
 *  minutes, and the next is set where one still will be. A read at the 2 minutes themselves would
 *  answer past them, so none goes then. */
function readOwed(client: QueryClient, issue: string): void {
  const held = stateOf(client).issues.get(issue);
  if (held === undefined) return;
  held.poll = undefined;
  const now = Date.now();
  const typed = [...held.waits.values()];
  if (!typed.some((at) => now < at + NEW_ROW_WAIT_MS)) return;
  const answer = held.prose ?? heldRead(client, issue);
  if (answer !== undefined && owesTree(answer)) readProse(client, issue);
  if (typed.some((at) => now + NEW_ROW_READ_MS < at + NEW_ROW_WAIT_MS)) {
    held.poll = window.setTimeout(() => readOwed(client, issue), NEW_ROW_READ_MS);
  }
}

/**
 * Sends the prose read of `issue` (this issue's R3) where a typed row within its 2 minutes waits
 * for its node to hold a rank and a `placement_seq` in the last one that answered: a plain request
 * of the tree route, `?kind=prose`, which no query of the cache holds, so no event and no refresh
 * reads it again. Its answer is held where no later one has answered, and places each row whose
 * node it holds so (`placeHeld`); a refused one is left: the next event or tick sends another.
 */
function readProse(client: QueryClient, issue: string): void {
  const held = stateOf(client).issues.get(issue);
  if (held === undefined || !lacksRank(held)) return;
  held.asked += 1;
  const asked = held.asked;
  void api.getIssueTree(issue, { kind: [PROSE_KIND] }).then(
    (answer) => {
      if (stateOf(client).issues.get(issue) !== held || asked < held.answered) return;
      held.answered = asked;
      held.prose = answer;
      placeHeld(client, issue);
    },
    () => undefined
  );
}

/** Whether a typed row of `held` within its 2 minutes has no node the last prose read holds with a
 *  rank and a `placement_seq`. */
function lacksRank(held: IssueRows): boolean {
  const now = Date.now();
  return [...held.waits].some(([blockId, at]) => {
    const row = held.rows.find((each) => each.blockId === blockId);
    if (row?.stage !== "typed" || now >= at + NEW_ROW_WAIT_MS) return false;
    const node = held.prose === undefined ? undefined : readNodeOf(held.prose, blockId);
    return node === undefined || placingOf({ node, place: row.place }).kind === "wait";
  });
}

/** The node of the new row `blockId` in `answer`: the block of the issue's own fragment whose
 *  block id is exactly that one. */
export function readNodeOf(answer: TreeAnswer, blockId: string): TreeAnswerNode | undefined {
  return (answer.nodes ?? []).find(
    (node) => node.kind === "block" && node.block_id === blockId && (node.document ?? null) === null
  );
}

/** The block ids `row` names in its place and in the moves pressed on it: of the rows it was made
 *  from or moved under or after. */
function namedIds(held: IssueRows, row: NewRow): string[] {
  const queued = (held.queued.get(row.blockId) ?? NO_MOVES).map((move) => move.body);
  return [row.place.body, ...queued].flatMap(({ after, parent }) =>
    typeof after === "string" ? [parent, after] : [parent]
  );
}

/** Whether `row` names a new row whose placing has not gone, or whose placing and the moves
 *  pressed on it before are not all taken (`nodeBusy`): its own placing waits for them, and then
 *  names that row by its node's read id (`withReadIds`). */
function waitsOnRow(client: QueryClient, issue: string, held: IssueRows, row: NewRow): boolean {
  return namedIds(held, row).some((id) => {
    if (id === row.blockId) return false;
    const other = held.rows.find((each) => each.blockId === id);
    if (other !== undefined && other.stage !== "waited" && other.stage !== "unsent") {
      return other.stage !== "placing" || nodeBusy(client, issue, other.node ?? id);
    }
    const node = held.readIds.get(id);
    return node !== undefined && nodeBusy(client, issue, node);
  });
}

/** `place` with each block id of a placed new row its body names written as that node's read id
 *  (`IssueRows.readIds`). */
function withReadIds(place: NewPlace, readIds: ReadonlyMap<string, string>): NewPlace {
  const { after, parent } = place.body;
  const body = {
    after: after === null ? null : (readIds.get(after) ?? after),
    parent: readIds.get(parent) ?? parent,
  };
  return { ...place, body };
}

/** Sends the one placing `PATCH` of each typed row of `issue` whose node the last prose read holds
 *  with a rank and a `placement_seq`, within its 2 minutes, and that waits for no other row
 *  (`waitsOnRow`), with that node, and then presses on the node's chain each move pressed on the
 *  row before, in press order. */
function placeHeld(client: QueryClient, issue: string): void {
  const held = stateOf(client).issues.get(issue);
  const prose = held?.prose;
  if (held === undefined || prose === undefined) return;
  const now = Date.now();
  for (const [blockId, at] of [...held.waits]) {
    const row = held.rows.find((each) => each.blockId === blockId);
    if (now >= at + NEW_ROW_WAIT_MS || row?.stage !== "typed") continue;
    if (waitsOnRow(client, issue, held, row)) continue;
    const node = readNodeOf(prose, blockId);
    if (node === undefined) continue;
    const placing = placingOf({ node, place: withReadIds(row.place, held.readIds) });
    if (placing.kind !== "send") continue;
    stopWait(client, issue, held, blockId);
    held.readIds.set(blockId, node.id);
    change(client, issue, blockId, (each) => ({ ...each, node: node.id, stage: "placing" }));
    const queued = held.queued.get(blockId) ?? NO_MOVES;
    held.queued.delete(blockId);
    const { body } = placing;
    void placeNode(client, issue, node.id, body, row.entry, node).then((outcome) => {
      if (outcome.status !== "taken") {
        refusedPlacing(client, issue, held, blockId, node.id);
        return;
      }
      // An outline that let the issue's rows go while the `PATCH` was out leaves none to place.
      if (stateOf(client).issues.get(issue) !== held) return;
      held.placed.set(blockId, { answer: outcome.answer, body });
      watchHeld(client, issue, held);
      letPlacedGo(client, issue);
    });
    for (const move of queued) void pressMove(client, issue, node.id, move.press).then(move.done);
  }
}

/** The placing of the row `blockId`, whose node is of read id `node`, was not taken: the outline
 *  hears of it, the row leaves the store - the node is drawn where the server keeps it
 *  (`node-writes.ts`' `refuse`) - and each new row that names it, or names one that does, sends no
 *  placing, and is drawn where the server keeps its block, with the line that says so (`unsent`). */
function refusedPlacing(
  client: QueryClient,
  issue: string,
  held: IssueRows,
  blockId: string,
  node: string
): void {
  for (const heard of [...held.refused]) heard(node, blockId);
  change(client, issue, blockId, () => undefined);
  const unsent = new Set([blockId]);
  for (let grown = true; grown; ) {
    grown = false;
    for (const row of held.rows) {
      if (unsent.has(row.blockId) || !namedIds(held, row).some((id) => unsent.has(id))) continue;
      unsent.add(row.blockId);
      grown = true;
    }
  }
  unsent.delete(blockId);
  const answer = drawnRead(client, issue);
  for (const id of unsent) {
    stopWait(client, issue, held, id);
    dropQueued(held, id);
    change(client, issue, id, (row) => {
      if (row.stage === "placing" || row.stage === "waited") return row;
      const view = answer === undefined ? undefined : heldWithNewRows(answer, held.rows);
      const own = view === undefined ? undefined : readNodeOf(view, row.blockId);
      const kept =
        own === undefined || view === undefined ? undefined : movedTo(view, own, { parent: issue });
      return { ...row, ...(kept === undefined ? {} : { moved: kept }), stage: "unsent" };
    });
  }
}

/**
 * Lets go each placed row of `issue` (`IssueRows.placed`) whose node Graph's held read holds where
 * its taken `PATCH` put it (`placement.ts`' `standsAt`): the answer drawn over the server's read
 * (`node-writes.ts`' `heldRead`), the node as the prose read gave it where that read does not hold
 * it, or a read since that holds the node there. A held read that holds no such node there - the
 * answer named a parent no page loaded holds, or no answer was given - keeps the row, drawn from
 * the words the reader left in it, until one does: let go then, no row would draw the node where
 * the row stands, which ends the editing in the row (`IssueTree.tsx`), and the letters the reader
 * types on go nowhere.
 *
 * TanStack Query tells the outline of a read in its notify manager's next flush, a timer on in a
 * browser, and the changes drawn over that read reach the outline at once (`node-writes.ts`'
 * `useDrawnTree`), where this store tells it at once: so the row leaves in a flush of the notify
 * manager (`notifyManager.schedule`), after the outline has drawn the node, and each row that
 * waited for it is placed then (`placeHeld`). Left at once, the outline would draw the read
 * before, for one render - the node where it held it, under another row's key or on no page it
 * holds - with the same end.
 */
function letPlacedGo(client: QueryClient, issue: string): void {
  const held = stateOf(client).issues.get(issue);
  const answer = heldRead(client, issue);
  if (held === undefined || answer === undefined) return;
  for (const [blockId, { answer: moved, body }] of [...held.placed]) {
    const node = readNodeOf(answer, blockId);
    if (node === undefined || !standsAt(answer, node, body, moved)) continue;
    held.placed.delete(blockId);
    notifyManager.schedule(() => {
      change(client, issue, blockId, () => undefined);
      placeHeld(client, issue);
    });
  }
  unwatchIdle(held);
}

/** Lets every row of `issue` go, with each of its timers, its watch, its listener of the feed and
 *  its hold of the room (`listen`), the moves pressed on its rows, which end dropped, and the
 *  records of the page's own change writes of `issue` (`api/own-writes.ts`). */
function endIssue(client: QueryClient, issue: string): void {
  letOwnWritesGo(client, issue);
  const { issues } = stateOf(client);
  const held = issues.get(issue);
  if (held === undefined) return;
  for (const deadline of held.deadlines.values()) window.clearTimeout(deadline);
  window.clearTimeout(held.poll);
  held.unwatch?.();
  held.unlisten?.();
  for (const blockId of [...held.queued.keys()]) dropQueued(held, blockId);
  issues.delete(issue);
  notify(client);
}

/** Holds the rows of `issue` while an outline of it is drawn: the last one to go lets them go, a
 *  task later, so an outline drawn again in the same commit keeps them. */
function holdIssue(client: QueryClient, issue: string): () => void {
  const held = issueOf(client, issue);
  held.holders += 1;
  window.clearTimeout(held.release);
  held.release = undefined;
  return () => {
    held.holders -= 1;
    if (held.holders > 0) return;
    held.release = window.setTimeout(() => {
      if (held.holders === 0) endIssue(client, issue);
    }, 0);
  };
}

/**
 * Keeps `press`, a move of the node of read id `node` of `issue` the node menu or an editor key
 * pressed (`RowMenu.tsx`, `move-keys.ts`), with the new row whose node it is, where that row's
 * placing has not gone yet (this issue's R1): judged on the read the verdicts read, the new rows
 * drawn in it at their places (`heldWithNewRows`), as a move past the loaded pages is drawn
 * (`placement.ts`' `provisional`), the row drawn at once where it puts it (`NewRow.moved`), and
 * pressed on the node's chain after its placing (`placeHeld`). Answers how the move ended once it
 * has; dropped where that read greys it. Undefined where `node` is no such row's - the placing of
 * its row went, or it is no new row - and the caller presses it on the node's chain itself.
 */
export function queueNewRowMove(
  client: QueryClient,
  issue: string,
  node: string,
  press: MovePress
): Promise<MoveOutcome> | undefined {
  const held = stateOf(client).issues.get(issue);
  const answer = drawnRead(client, issue);
  if (held === undefined || answer === undefined) return undefined;
  const row = newRowOf(held.rows, answer, node);
  if (row?.stage !== "drawn" && row?.stage !== "typed") return undefined;
  const view = heldWithNewRows(answer, held.rows);
  const own = readNodeOf(view, row.blockId);
  const planning = own === undefined ? undefined : drawnPlanningOf(client, issue, own.id);
  if (own === undefined || planning === undefined) return undefined;
  const { closed, entry, row: from, zoomRoot } = press;
  const verdict = placementOf({
    ...planning,
    closed,
    held: view,
    node: own.id,
    provisional: true,
    row: from,
    unplaced: true,
    zoomRoot,
  })[entry];
  if (verdict.kind === "grey")
    return Promise.resolve({ reason: verdict.reason, status: "dropped" });
  if (verdict.kind !== "move") return Promise.resolve(DROPPED);
  const { promise, resolve } = Promise.withResolvers<MoveOutcome>();
  held.queued.set(row.blockId, [
    ...(held.queued.get(row.blockId) ?? NO_MOVES),
    { body: verdict.body, done: resolve, press },
  ]);
  const moved = movedTo(view, own, verdict.body);
  change(client, issue, row.blockId, (each) => ({ ...each, moved }));
  return promise;
}

/** Where `own`, a new row's node in `view`, the read the verdicts read, is drawn once it stands at
 *  the place `body` asks for (`NewRowMoved`): under the row of its parent there, right after the
 *  row of the child before it there that the outline draws in a row of its own, or first. */
function movedTo(view: TreeAnswer, own: TreeAnswerNode, body: MoveBody): NewRowMoved | undefined {
  const moved = withNodeAt(view, own, body);
  const nodes = moved.nodes ?? [];
  const parent = nodes.find((each) => each.id === own.id)?.parent;
  if (parent === undefined || parent === null) return undefined;
  const siblings = nodes.filter(
    (each) =>
      each.parent?.id === parent.id &&
      each.role !== "context" &&
      each.state !== "gone" &&
      !Object.hasOwn(ITEM_BLOCK_KINDS, each.kind)
  );
  const before = siblings[siblings.findIndex((each) => each.id === own.id) - 1];
  return {
    after: before === undefined ? null : rowReadIds(moved, before.id),
    body,
    under: rowReadIds(moved, parent.id),
  };
}

/**
 * The new rows of `issue` (`NewRow`), in the order they were made, under the page's query
 * client, held while the caller is drawn (`holdIssue`). None where `issue` is undefined: an
 * outline that is not Graph's.
 */
export function useNewRows(issue: string | undefined): readonly NewRow[] {
  const client = useQueryClient();
  const state = stateOf(client);
  const subscribe = useCallback(
    (listener: () => void) => subscribeNewRows(client, listener),
    [client]
  );
  const rows = useSyncExternalStore(subscribe, () =>
    issue === undefined ? NO_ROWS : (state.issues.get(issue)?.rows ?? NO_ROWS)
  );
  useEffect(() => (issue === undefined ? undefined : holdIssue(client, issue)), [client, issue]);
  return rows;
}

/** Notes, at each edit of the reader's in a row's editor (`useNodeEditing.ts`' `onOwnEdit`), the
 *  words it left in the block of a new row of `issue` the row draws (`noteNewRowWords`). */
export function useNewRowWords(
  issue: string | undefined
): (row: string, block: DisplayTree) => void {
  const client = useQueryClient();
  return useCallback(
    (row, block) => {
      if (issue !== undefined) noteNewRowWords(client, issue, row, editWords(block));
    },
    [client, issue]
  );
}

/** Whether a new row of `stage` is drawn where the server keeps its block once a read holds its
 *  node: one whose 2 minutes are up, and one whose placing is never sent. */
function keptByServer(stage: NewRowStage): boolean {
  return stage === "waited" || stage === "unsent";
}

/**
 * `root`, the tree Graph draws, with each new row of `rows` drawn at its place (R3): under the
 * row of its `under`, right after the child its place names, or first where it names none - or,
 * where moves pressed on it before its placing went put it elsewhere, there (`NewRow.moved`) -
 * the node the read holds by the row's block id moved there from where the server keeps it, or,
 * while the read holds none, a prose row of the reader's own drawn from the row alone, with the
 * words they left in it. A row whose 2 minutes are up, or whose placing is never sent, is drawn
 * where the server keeps it once a read holds its node. A row whose parent the tree does not draw
 * is left out. The row keeps its key throughout - the path to its parent and its block id, the
 * node's id in the tree (`tree-nodes.ts`' `treeIdOfNode`) - so it is the one row from the first
 * frame to the placed node's, and the caret in it stays.
 */
export function withNewRows(root: TreeNode, rows: readonly NewRow[]): TreeNode {
  let drawn = root;
  for (const row of rows) {
    const node = ownPathWhere(drawn, (each) => each.id === row.blockId)?.at(-1);
    const read = node?.readId === undefined ? undefined : node;
    if (keptByServer(row.stage) && read !== undefined) continue;
    const rest = read === undefined ? drawn : (withoutChild(drawn, row.blockId) ?? drawn);
    const { moved } = row;
    const under =
      moved === undefined
        ? row.under
        : ownPathWhere(rest, (each) => moved.under.includes(each.readId ?? each.id))?.at(-1)?.id;
    if (under === undefined) continue;
    const after = moved === undefined ? row.place.after : moved.after;
    const named = after === null ? null : typeof after === "string" ? [after] : after;
    drawn = withChild(rest, under, named, read ?? rowNode(row)) ?? drawn;
  }
  return drawn;
}

/**
 * `root`, the tree built from Graph's held read, with each change of `changes` pressed and not
 * answered yet drawn over it (this issue's R1): a move's node stands where `drawn`, the read the
 * page draws (`node-writes.ts`' `drawnRead`), stands it, the tree built under it moved whole; a
 * delete's node is out of the tree, each node Dispatch keeps under it left where that read stands
 * it (`cutForDelete`). The nodes the changes place are put in the order that read holds them,
 * whatever order they were pressed in, so the parent and the nodes before each of them there
 * already stand where that read stands them, and the siblings stand in its order: a later press
 * may move a node an earlier one's place stood after. Only the nodes on the path above a place a
 * change left or goes to are made anew - their children and their counts change - so every other
 * node of the tree, the moved subtree's among them, is the object the build made, and a press
 * costs the depth of its place and builds no tree.
 *
 * Every place is read from `drawn`, so a change drawn where its body asked for it, one drawn
 * provisionally and one drawn past the loaded pages - after the last row the page draws - each
 * stand where the page's read of them stands them, and no rule of a place is written twice. A
 * change whose node the tree draws nowhere moves nothing: a new row's placing before a read holds
 * its node is its own row's to draw (`withNewRows`), and a node a view left out has no row. A
 * node drawn at more than one place is moved at its own placement; its transclusions stand where
 * they stand until the answer.
 */
export function withPendingChanges(
  root: TreeNode,
  changes: readonly PendingChange[],
  drawn: TreeAnswer | undefined
): TreeNode {
  if (changes.length === 0 || drawn === undefined) return root;
  const placed = new Set<string>();
  const cut: TreeNode[] = [];
  for (const change of changes) {
    if (change.kind !== "cut") {
      placed.add(change.node);
      continue;
    }
    const own = ownPathWhere(root, (each) => each.readId === change.node)?.at(-1);
    if (own === undefined) continue;
    cut.push(own);
    for (const kept of keptUnder(own, drawn)) placed.add(kept);
  }
  let tree = root;
  for (const { id } of drawn.nodes ?? []) {
    if (placed.size === 0) break;
    if (placed.delete(id)) tree = withNodeDrawn(tree, drawn, id);
  }
  for (const own of cut) tree = withoutChild(tree, own.id) ?? tree;
  return tree;
}

/** `root` with the node of read id `node` where `drawn`, the read the page draws, stands it
 *  (`withPendingChanges`): its own row, with the tree built under it, taken out of its place and
 *  put back under the row of the node it stands under there - at the top level where that read
 *  holds no such node - right after the row of the nearest node before it there that the tree
 *  draws under that one, and first where it draws none of them. `root` itself where the tree draws
 *  no such node, or draws no row of a node it stands under that the read holds. */
function withNodeDrawn(root: TreeNode, drawn: TreeAnswer, node: string): TreeNode {
  const own = ownPathWhere(root, (each) => each.readId === node)?.at(-1);
  const place = placeDrawn(drawn, node);
  if (own === undefined || place === undefined) return root;
  const rest = withoutChild(root, own.id);
  if (rest === undefined) return root;
  const { parent } = place;
  const under =
    parent === null
      ? rest
      : ownPathWhere(rest, (each) => (each.readId ?? each.id) === parent)?.at(-1);
  if (under === undefined) return root;
  const after = place.before.find((id) =>
    under.children.some((child) => !child.transcluded && (child.readId ?? child.id) === id)
  );
  return withChild(rest, under.id, after === undefined ? null : [after], own) ?? root;
}

/** Where `drawn`, the read the page draws, stands the node of read id `node`: the read id of the
 *  node it stands under there, and the read ids of the nodes before it under that one, the
 *  nearest first; undefined where that read holds no such node, or holds it under none. Where that
 *  read holds no node of its parent - the head comment of a reply on an older comment page, which
 *  draws no row - the parent is null and the nodes before it are every node before it: the tree
 *  read stands a node whose parent no page holds at the top level, where the read stands it
 *  (`tree-nodes.ts`' `walkOf`). */
function placeDrawn(
  drawn: TreeAnswer,
  node: string
): { readonly parent: string | null; readonly before: readonly string[] } | undefined {
  const nodes = drawn.nodes ?? [];
  const at = nodes.findIndex((each) => each.id === node);
  const parent = nodes[at]?.parent?.id;
  if (parent === undefined) return undefined;
  const held = nodes.some((each) => each.id === parent);
  const before: string[] = [];
  for (let step = at - 1; step >= 0; step -= 1) {
    const each = nodes[step];
    if (each !== undefined && (!held || each.parent?.id === parent)) before.push(each.id);
  }
  return { before, parent: held ? parent : null };
}

/** The read ids of the nodes under `node` that `drawn`, the read the page draws, holds still, the
 *  highest of each branch, in the order the tree draws them: the nodes Dispatch keeps when a
 *  delete takes the node (`node-writes.ts`' `cutForDelete`), which it hangs under the node's
 *  parent. */
function keptUnder(node: TreeNode, drawn: TreeAnswer): string[] {
  const held = new Set((drawn.nodes ?? []).map((each) => each.id));
  const found: string[] = [];
  const walk = (one: TreeNode): void => {
    for (const child of one.children) {
      if (child.transcluded) continue;
      if (child.readId !== undefined && held.has(child.readId)) found.push(child.readId);
      else walk(child);
    }
  };
  walk(node);
  return found;
}

/** `root`, the tree built from Graph's held read of `issue`, as Graph draws it (this issue's R1):
 *  with each change of the issue pressed and not answered yet drawn over it
 *  (`withPendingChanges`), at the place the read the page draws gives it; `root` itself where
 *  none is pending, and where `issue` is undefined - an outline that is not Graph's. The caller
 *  is drawn again at each change of the issue's changes, so a press draws its change in the
 *  render it asks for, and an answer that settles it draws no second place. */
export function useChangesDrawn(issue: string | undefined, root: TreeNode) {
  const client = useQueryClient();
  const { pending } = useIssueChanges(issue);
  const drawn = useMemo(
    () =>
      issue === undefined ? root : withPendingChanges(root, pending, drawnRead(client, issue)),
    [client, issue, pending, root]
  );
  return { drawn, pending };
}

/** The prose row a new row draws while the tree holds no node of it: the words the reader left
 *  in it, under the block id the page chose, and the read id of its node once its placing has
 *  gone (`NewRow.node`), which the prose read gave and Graph's held read holds only once the
 *  placing is taken - so the row the reader is typing in is the node's own row from that press,
 *  and what reads a row by its node reads it there. */
function rowNode(row: NewRow): TreeNode {
  return {
    alsoUnder: [],
    ...(row.author === undefined ? {} : { author: row.author }),
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    id: row.blockId,
    question: false,
    ...(row.node === undefined ? {} : { readId: row.node }),
    replaced: false,
    text: row.words,
    transcluded: false,
    type: "prose",
    waiting: false,
  };
}

/** `node` with its own child `id`, at any depth, left out, and the counts above it lowered;
 *  undefined where it holds none. */
function withoutChild(node: TreeNode, id: string): TreeNode | undefined {
  for (const [at, child] of node.children.entries()) {
    if (child.transcluded) continue;
    const inner = child.id === id ? null : withoutChild(child, id);
    if (inner === undefined) continue;
    const children = [...node.children];
    if (inner === null) children.splice(at, 1);
    else children[at] = inner;
    const left = inner === null ? child.held + 1 : child.held - inner.held;
    return { ...node, children, held: node.held - left };
  }
  return undefined;
}

/** `node` with `child` under its own node `under` (`TreeNode.id`), at any depth, right after that
 *  node's child of a read id of `after` - last where it holds none such - or first where `after` is
 *  null, and the counts above it raised; undefined where it holds no such node. */
function withChild(
  node: TreeNode,
  under: string,
  after: readonly string[] | null,
  child: TreeNode
): TreeNode | undefined {
  const raised = node.held + child.held + 1;
  if (node.id === under) {
    const children = [...node.children];
    const before = children.findIndex(
      (each) => !each.transcluded && after?.includes(each.readId ?? each.id) === true
    );
    children.splice(after === null ? 0 : before === -1 ? children.length : before + 1, 0, child);
    return { ...node, children, held: raised };
  }
  for (const [at, each] of node.children.entries()) {
    if (each.transcluded) continue;
    const inner = withChild(each, under, after, child);
    if (inner === undefined) continue;
    const children = [...node.children];
    children[at] = inner;
    return { ...node, children, held: raised };
  }
  return undefined;
}

/**
 * `answer`, Graph's read as the page draws it, as the node menu's verdicts and the editor's keys
 * read it (`placement.ts`): with the node of each new row of `rows` whose placing has not been
 * taken standing where its row is drawn - at its place, or where the moves pressed on it put it
 * (`NewRow.moved`) - the node `answer` holds by the row's block id, or one made of the row, named
 * by its block id, with no `placement_seq`, where it holds none; with no rank either way, so no
 * move of a placed node names it, and marked as a new row's (`markNewRow`), which a new row's own
 * verdicts read as ranked where it stands. A row whose parent the read lacks adds none, and a row
 * whose 2 minutes are up or whose placing is never sent moves none.
 */
export function heldWithNewRows(answer: TreeAnswer, rows: readonly NewRow[]): TreeAnswer {
  let view = answer;
  for (const row of rows) {
    const body = row.moved?.body ?? row.place.body;
    const nodes = view.nodes ?? [];
    const parent = nodes.find((node) => names(node, body.parent));
    const read = readNodeOf(view, row.blockId);
    if (parent === undefined || (keptByServer(row.stage) && read !== undefined)) continue;
    view = withNodeAt(view, read ?? madeNode(row, parent), body);
    const placed = view.nodes ?? [];
    const at = placed.findIndex((node) => node.id === (read?.id ?? row.blockId));
    const own = placed[at];
    if (own === undefined) continue;
    const marked = markNewRow({ ...own, rank: null });
    view = { ...view, nodes: [...placed.slice(0, at), marked, ...placed.slice(at + 1)] };
  }
  return view;
}

/** The node a new row stands for while no read holds its block: a paragraph of the issue's own
 *  fragment under `parent`, named by the row's block id, with no rank and no `placement_seq`. */
function madeNode(row: NewRow, parent: TreeAnswerNode): TreeAnswerNode {
  return {
    attributes: null,
    author: row.author === undefined ? null : [row.author],
    block_id: row.blockId,
    id: row.blockId,
    kind: "block",
    made_at: null,
    parent: parentRefOf(parent),
    placement_seq: null,
    rank: null,
    role: "tree",
    state: "live",
    supertag: "block",
    text: row.words,
    text_tree: { content: [{ type: "paragraph" }], type: "doc" },
    visibility: "project",
  };
}

/** The new row of `rows` whose node the read id `node` names: one named by its block id while the
 *  read does not hold it, the node its placing went for, or the node `answer` holds by that block
 *  id; undefined where none of `rows` is it. */
function newRowOf(
  rows: readonly NewRow[],
  answer: TreeAnswer | undefined,
  node: string
): NewRow | undefined {
  return rows.find(
    (row) =>
      row.blockId === node ||
      row.node === node ||
      (answer !== undefined && readNodeOf(answer, row.blockId)?.id === node)
  );
}

/** Whether the node of read id `node` is a new row's of `rows` whose placing the server has not
 *  taken (`letPlacedGo`). */
export function newRowUnplaced(
  rows: readonly NewRow[],
  answer: TreeAnswer | undefined,
  node: string
): boolean {
  return newRowOf(rows, answer, node) !== undefined;
}

/** Graph's drawn read of `issue` (`drawnRead`) with the issue's new rows drawn into it
 *  (`heldWithNewRows`); undefined where Graph holds no read of the issue. */
export function drawnWithNewRows(client: QueryClient, issue: string): TreeAnswer | undefined {
  const read = drawnRead(client, issue);
  return read === undefined ? undefined : heldWithNewRows(read, newRowsOf(client, issue));
}

/** The line the row of the node `id` (`TreeNode.id`) draws as a new row (R3): that its block is
 *  saved and not yet placed, past its 2 minutes or where its placing is never sent, else that it
 *  stands after the spec's blocks, where its place says so; undefined for any other row. */
export function newRowLine(rows: readonly NewRow[], id: string): string | undefined {
  const row = rows.find((each) => each.blockId === id);
  if (row === undefined) return undefined;
  if (keptByServer(row.stage)) return ANSWER_LINES.saved_not_placed;
  return row.line === undefined ? undefined : ANSWER_LINES[row.line];
}
