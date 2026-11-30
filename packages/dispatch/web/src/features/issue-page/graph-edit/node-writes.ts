import type { DeleteCountMoved, NodeDeleted, NodeMoved } from "@legion/contracts";
import { hashKey, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useCallback, useMemo, useSyncExternalStore } from "react";

import {
  ApiError,
  api,
  REQUEST_DEADLINE_MS,
  type WriteRequest,
  withIfMatch,
  writeRequest,
} from "../../../api/client";
import { recordOwnWrite } from "../../../api/own-writes";
import { type Query, routeUrl } from "../../../api/paths";
import { TREE_FILTERS } from "../../../api/queries";
import { type RefreshTarget, refreshQueries } from "../../../api/query-refresh";
import { newSendKey } from "../../../lib/send-key";
import { plainWrite, writesOf } from "../../writes/write-store";
import type { Outline } from "../lenses/lens-reads";
import { ANSWER_LINES, CONTROL_LABELS } from "../page-words";
import { nextTreeCursor } from "../tree-read/tree-nodes";
import {
  outlineQuery,
  readNextTreePage,
  type TreeAnswer,
  type TreeAnswerNode,
  viewKey,
} from "../tree-read/tree-read";
import {
  addPending,
  changesOf,
  dropPending,
  type IssueChanges,
  type PendingChange,
  repointPending,
  subscribeIssueChanges,
  type TakenEntry,
  type TakenMove,
  takeAnswer,
  takeCut,
  useIssueChanges,
} from "./pending-changes";
import {
  type Entry,
  type GreyReason,
  type MoveBody,
  type MoveEntry,
  memoIn,
  NO_IDS,
  names,
  openOf,
  type PlacementInput,
  type PlacementRow,
  placementOf,
  type SiblingPlace,
  siblingPlace,
  type TakenPlace,
} from "./placement";

/**
 * The writes of Graph's node menu (R4, R6, R7 and R8 of this part's spec): the moves of a node,
 * its delete and the delete's dry run, the line a row draws for a write that did not go, and the
 * reads of the outline after them. The menu (`RowMenu.tsx`) and the editor's keys call these
 * same writes.
 *
 * Every move and every delete is one write of the write store (`Writes.run`), kept for a reload
 * with its request, its `If-Match` among it (`withIfMatch`), on the node's own line of the store
 * (`node:<key>:<read id>`), and holding the issue's tree reads while it is out (`issue`). The dry
 * run is no write: it goes with `api.send` beside the store, is kept nowhere, holds nothing and
 * sends no `If-Match` (`dryRunDelete`).
 *
 * The cache holds Graph's read as the server answered it (`serverRead`): no act of this file
 * writes a node's place into it. Each move and placing the server took is kept apart, by issue, in
 * the order taken (`pending-changes.ts`' `TakenEntry`), until a read of the outline that began
 * after it was taken answers, and the page plans each act on the server's read with each of them
 * written over it (`heldRead`): the answer's `parent`, `after` and `placement_seq`, and nothing
 * else, so every other field of the node stays as the read answered it. Where the answer names
 * the parent the body named, the node is written at the place its body asked for, since under
 * that parent the answer's `after` stands for that place, or for a gone sibling no read holds:
 * right after the sibling the body names, first in its band where the body's `after` was null,
 * last in its band where it named none. Under another parent - another writer changed the tree
 * first - it is written right after the sibling the answer names, or, where the read holds no such
 * node, at the place in its band the body's `after` asked for. An `after` that names the issue's
 * memo puts the node where the memo stands among the ranked children, after the issue's
 * conversation. The memo then goes where the server's walk stands it (`placement.ts`'
 * `siblingPlace`): right after the node where the place stands before it by rank and the server's
 * read shows that place, whether the server named it its memo or not, since the server then stands
 * the callout after the node by rank; first among the issue's children otherwise, but only where
 * the server named it: where the read stands that callout first among the issue's children, as the
 * server's walk names its memo only where the first of the issue's ordered children is a callout
 * (`memoFirst`, `docs/query_record.go`), and its tree read then leads the issue's children with it
 * (`leadClass`, `api/issue_tree_read.go`). A callout the read holds at its rank, after another
 * child, the server did not name, and it moves nowhere then. Whether the server's read shows a
 * place is read on that read, with the child an `after` names looked up where the earlier entries
 * put it, and with no node whose latest taken move it does not show as evidence (`readingOf`).
 * Each read of the server is drawn over anew, every taken move in order, so each is placed among
 * the children that read holds, a page read since among them.
 *
 * The page draws each move from its press until its answer (this issue's R1 and R2): the move's
 * body, made at the press on the read the page draws (`drawnRead`), is a pending change of the
 * issue (`pending-changes.ts`), written over the held read at the place the body asks for as an
 * entry with no answer is, so the row stands at its new place at once and a second move pressed
 * before the first answers goes from where the first left it (`pressMove`). The node menu and the
 * editor's keys judge each move on that read (`drawnPlanningOf`). A taken answer is kept and the
 * pending change leaves in one change of the store, so the row stands where the press drew it,
 * and moves once where the answer names another parent; a refusal or a drop takes its node's
 * pending changes out in one change, and no other node's. A move whose place stands past the
 * loaded pages is drawn last under its new parent, after the rows the pages hold, from a body
 * made only to be drawn (`placement.ts`' `provisional`), and the next pages are read from the
 * press until the read shows its place (`readForPending`), each page once, as the chain's own
 * reads join them.
 *
 * A delete is drawn from its confirm's press until its answer the same way (this issue's R1 and
 * R2, its Design's "Delete"): a pending change cuts its node out of the read the page draws, with
 * the node's whole held subtree but each node Dispatch keeps - an ask, an `:::ask` block, a
 * comment, a message, a document, a child issue - which it hangs by rules it alone holds, and
 * which stands under the node's parent, at its place, until a read of the server draws it where
 * Dispatch hangs it (`cutForDelete`). A taken delete is kept as a cut of the issue in the same
 * change of the store that takes the pending one out, so nothing drawn changes (`takeCut`). A
 * refusal takes its node's pending changes out in one change of the store, once each outcome is
 * told, so the rows stand back at their held place in the render of the refusal: the refused
 * act's change and each later move's, which goes unsent, and no later delete's, which stays
 * queued and drawn. A refusal that says the node is gone (`409 NODE_GONE`, 404) keeps the node cut
 * in that change instead, until the read it sends answers (`refuse`).
 *
 * The acts of one node wait in one chain, in press order, whichever hook pressed them. A move's
 * body is made by `placement.ts` again as the move's turn comes, on the held read with the
 * answers before it written in, so no body goes on a guess, with the nodes whose children may go
 * on past the loaded pages as the server's walk stands them (`openOf`); where it names another
 * place than the one drawn, the pending change is drawn there, and the row moves once. A move of
 * a node whose latest taken move stands right after a sibling past the loaded pages, or one that
 * names or passes a sibling drawn at a place the server's read does not show, reads the next page
 * first (R4, `planningOf`), in the menu and in the chain, and draws R8's line where that page is
 * refused. A move whose entry is grey by then is dropped with its reason, and so is each move
 * after it; a refusal of an act drops each move after it too, and the row's line says why and how
 * many moves were not sent. A delete waits its turn the same way and goes with the
 * `placement_seq` that read holds then. Where the body, or the node itself, stands on a page the
 * page has not loaded, that page is read first (`readNextTreePage`). If a move's answer puts the
 * node at a place the server's read does not show, the chain reads up to that place before
 * planning the next act (`readToPlace`), and reads for no place a read cannot hold: an `after`
 * that names a gone sibling, which no read holds, where the loaded pages hold the parent's
 * children that stand before the place the body asked for - each child of the earlier bands where
 * the body's `after` was null, each child of the node's band otherwise. That is read on the
 * server's read as the answer comes, and on each page read after it (`shownOn`). A page read
 * after a move can hold the moved node again, where the server's walk stands it then: the page
 * draws and plans that copy alone (`withoutStaleCopies`). If no pages are needed, the next act
 * goes out within the answer's own reaction, before the write store's hold on the tree reads ends
 * (`subscribeTreeFreshness`). The editor's move keys check `NodeWrites.busy` so a key that is grey
 * on the drawn read while an act is out waits its turn, rather than being judged on a read that
 * act's answer is about to change; such a key is drawn from its turn.
 *
 * A new row's node (R3) is placed the same way, on its own chain (`placeNode`): one `PATCH` of
 * the place its entry gave it, under the `placement_seq` the read that first held it ranked
 * answered, its answer kept as a move's is and handed to `new-rows.ts`, which lets the new row go
 * once the held read holds the node where the `PATCH` put it (`placement.ts`' `standsAt`): ranked
 * under the parent the answer names, or, where no answer came, under the body's parent at the
 * place the body asked for.
 *
 * Each change write - a move's `PATCH`, a placing's `PATCH` and a `DELETE` - goes under a key
 * minted for it, the same on each attempt, which marks each event the write causes
 * (`Dispatch-Write-Key`, this issue's R6); the key is recorded as the page's own before the write
 * goes, with whether the Decisions read holds or ties the change's node (`sendChange`,
 * `api/own-writes.ts`), so an event of the page's own write reads no tree of the issue (R3).
 *
 * A taken move or placing reads no page of the outline: its answer and its body give the node's
 * place, and the rank and the attributes the answer does not give change nothing the page reads.
 * Nor does a taken delete whose held subtree holds only nodes the delete takes, as many as its
 * confirm named: its answer takes them all (`keptUnderDelete`). Once a node's chain is empty after
 * either, the page marks stale Conversation's read and each view of the issue, which the write
 * store's hold reads once as it ends where the page draws them, and the rest when a view next
 * draws them (`markOutlinesStale`). Once it is empty after any other taken delete, a move or
 * placing that landed with no answer, or a refusal that says the page read a stale tree or a node
 * that is gone (412, `409 NODE_GONE`, 404), the page reads each outline read it holds again, once,
 * its loaded pages included (`readOutlinesAgain`). After any other refusal it reads nothing. A
 * retype, a write of the room that sends no request, has them read again once it is taken, or
 * once its node's chain is empty where one waits (`readAfterRoomWrite`). No word of this file is
 * a literal: each is `ANSWER_LINES`' or `CONTROL_LABELS`', from `page-words-r.ts`.
 */

/** The route of a node's move and of its delete (the tree model's R7). */
const NODE_ROUTE = "/api/v1/issues/{key}/nodes/{id}";

/** What the delete takes in its query: `dry_run`, or the `expected_count` the confirm named. */
type DeleteQuery = Query<typeof NODE_ROUTE, "delete">;

/** The refusal codes that do more than draw their words (R6, R8): a node that is gone, a
 *  container a move or a delete would leave empty, and a delete whose count has moved. */
const NODE_GONE = "NODE_GONE";
const CONTAINER_WOULD_EMPTY = "CONTAINER_WOULD_EMPTY";
const DELETE_COUNT_MOVED = "DELETE_COUNT_MOVED";

/** The statuses that say the page's tree is stale: the node is not where the page read it
 *  (412), or the reader may not see it (404). */
const PRECONDITION_FAILED_STATUS = 412;
const NOT_FOUND_STATUS = 404;

/** The page's words by key, for the words of a refusal code: `refused_` and the code in lower
 *  case. The words table is the one list of the codes that have words of their own. */
const WORDS: Readonly<Record<string, string>> = ANSWER_LINES;

/** The kind a refusal names a container by, from the type of the first block its node's text
 *  holds: a list item, of a bulleted or a numbered list, or a callout. */
const CONTAINER_KINDS: Readonly<Record<string, string>> = {
  bullet_list: CONTROL_LABELS.container_list_item,
  callout: CONTROL_LABELS.container_callout,
  list_item: CONTROL_LABELS.container_list_item,
  ordered_list: CONTROL_LABELS.container_list_item,
};

/** The outline reads the page may hold (`Outline`), each read again after the writes. */
const OUTLINES: readonly Outline[] = ["graph", "conversation"];

/** The two entries that make a new row (R3), whose node one `PATCH` places (`placeNode`). */
export type NewEntry = Extract<Entry, "new_below" | "new_under">;

/** The line a row draws for a write that did not go (R8). */
export interface RefusalLine {
  /** The whole line, in the page's words. */
  readonly text: string;
  /** The read id of the row a `409 CONTAINER_WOULD_EMPTY` links to, where the held tree shows the
   *  node's parent as a list item or a callout. */
  readonly container?: string;
  /** Whether the page reads the tree again: a 412, a `409 NODE_GONE`, a 404. */
  readonly reads: boolean;
  /** Whether the row leaves where that read lacks it: a `409 NODE_GONE`, a 404. */
  readonly gone: boolean;
  /** Whether a press on the line tries the act again: the fallback line alone. */
  readonly retry: boolean;
}

/** What `refusalLine` names a container from: the held outline read, and the read id of the
 *  node that was written. */
export interface RefusalContext {
  readonly held: TreeAnswer;
  readonly node: string;
}

/** The line of one row (`NodeWrites.lines`): `refusalLine`'s, then how many moves were dropped,
 *  with the act made again (`again`) where it is the fallback line, answering how the act made
 *  again ended, as `move` and `remove` do: a delete's `count_moved` opens the confirm again. */
export interface NodeLine {
  readonly text: string;
  readonly container?: string;
  readonly again?: {
    /** Makes the act again. */
    readonly act: () => Promise<MoveOutcome | DeleteOutcome>;
    /** Whether `act` moves the node, a move or a new row's placing, and not a delete. */
    readonly moves: boolean;
  };
}

/** How a move ended: taken; refused, sent or with its page unread; or dropped unsent, with the
 *  reason its entry turned grey, or with none behind a refusal or for a node the held read no
 *  longer holds. */
export type MoveOutcome =
  | { readonly status: "taken" }
  | { readonly status: "refused"; readonly line: RefusalLine }
  | { readonly status: "dropped"; readonly reason?: GreyReason };

/** How a new row's placing ended (`placeNode`): as a move ends, a taken one with the server's
 *  answer, null for a landing that gave none. */
export type PlaceOutcome =
  | { readonly status: "taken"; readonly answer: NodeMoved | null }
  | Exclude<MoveOutcome, { readonly status: "taken" }>;

/** How a confirmed delete ended: taken; refused with the count the delete takes now, which the
 *  confirm names when it opens again (`409 DELETE_COUNT_MOVED`); refused; or dropped unsent, for
 *  a node the held read no longer holds. */
export type DeleteOutcome =
  | { readonly status: "taken" }
  | { readonly status: "count_moved"; readonly count: DeleteCountMoved["count"] }
  | { readonly status: "refused"; readonly line: RefusalLine }
  | { readonly status: "dropped" };

/** A delete the server refused with the count it takes now (`409 DELETE_COUNT_MOVED`), as the
 *  outline hears of it (`useDeleteCountMoved`): the node's read id, that count, and the refusal's
 *  own number, one more at each refusal of the issue, which tells one from the next. */
export interface MovedCount {
  readonly node: string;
  readonly count: DeleteCountMoved["count"];
  readonly seq: number;
}

/** What the delete's dry run answered (R6): the count the delete takes; a refusal, with its
 *  line; or no count read (a 5xx, any other code, no answer), which a press asks for again. */
export type DeleteCount =
  | { readonly status: "counted"; readonly count: NodeDeleted["count"] }
  | { readonly status: "refused"; readonly line: RefusalLine }
  | { readonly status: "failed" };

/** The issue the writes are for, as the page holds it. */
export interface NodeWritesIssue {
  readonly closed: boolean;
  readonly key: string;
  readonly zoomRoot?: string;
}

/** The writes of Graph's node menu for one issue (`useNodeWrites`). */
export interface NodeWrites {
  /** Queues `entry` for the node of read id `node`, from `row` as `placementOf` takes it, drawn at
   *  its new place from the press (`drawnRead`), and answers once it is taken, refused or
   *  dropped. */
  readonly move: (node: string, entry: MoveEntry, row?: PlacementRow) => Promise<MoveOutcome>;
  /** The delete's dry run of the node (`dryRunDelete`). Once `signal` aborts it rejects with the
   *  signal's reason, and its answer is dropped. A refusal that says the node is gone reads the
   *  outline reads again. */
  readonly count: (node: string, signal?: AbortSignal) => Promise<DeleteCount>;
  /** The confirmed delete of the node: the rows of the node and of its held subtree, each node
   *  Dispatch keeps aside, leave the drawing at the call (`drawnRead`) and come back where it is
   *  refused; sent once each act queued before it has ended, with the newest `placement_seq` and
   *  `expectedCount` as confirmed. It is never sent again by itself. */
  readonly remove: (node: string, expectedCount: number) => Promise<DeleteOutcome>;
  /** The line of each row of the issue a refusal or a drop wrote, by read id, until the next act
   *  of that node. */
  readonly lines: ReadonlyMap<string, NodeLine>;
  /** Draws `reason`, why a move key's entry is grey for the node of read id `node`, as the line
   *  of its rows (R4: at a grey edge a key writes nothing, and the row shows the entry's reason),
   *  until the node's next act. Nothing is sent or queued. */
  readonly grey: (node: string, reason: GreyReason) => void;
  /** Whether an act of the node of read id `node` is out or waiting in its chain: until its last
   *  act ends, the held read is one an answer of the chain is about to change, so a move pressed
   *  then that the drawn read greys is judged at its turn (`move`), never on that read. */
  readonly busy: (node: string) => boolean;
}

/** What a move carries from its press to its turn. */
export interface MovePress {
  readonly closed: boolean;
  readonly entry: MoveEntry;
  readonly row: PlacementRow | undefined;
  readonly zoomRoot: string | undefined;
}

interface MoveAct extends MovePress {
  readonly kind: "move";
  readonly done: (outcome: MoveOutcome) => void;
  /** The id of the pending change that draws the move until its answer (`pending-changes.ts`):
   *  made at the press, or at the move's turn where the drawn read greyed it at its press. */
  pending: number | undefined;
  /** Whether a page read from the press for the move's place was refused (`readForPending`): the
   *  reads for that place end there, and the chain reads for it no more once the move is taken. */
  pageRefused: boolean;
}

interface DeleteAct {
  readonly kind: "delete";
  readonly count: number;
  readonly done: (outcome: DeleteOutcome) => void;
  /** The id of the pending change that cuts the node out of the drawing from the confirm's press
   *  until the answer (`pending-changes.ts`). */
  readonly pending: number;
}

/** The one `PATCH` that places a new row's node where R3 puts it (`new-rows.ts`), from the entry
 *  that made the row: its body is the place `placement.ts` gave the row as it was made, and it
 *  goes under the node's `placement_seq` as the prose read gave it (`held`), the node the read of
 *  the issue's prose blocks answered with a rank, which Graph's read may not hold; with none given,
 *  as the held read holds the node at its turn. It is drawn at its place from its press until its
 *  answer (`pending`). */
interface PlaceAct {
  readonly kind: "place";
  readonly body: MoveBody;
  readonly entry: NewEntry;
  readonly held: TreeAnswerNode | undefined;
  readonly done: (outcome: PlaceOutcome) => void;
  readonly pending: number;
}

type Act = MoveAct | DeleteAct | PlaceAct;

/** The acts of one node of one issue, in press order, the first of them the one whose turn it
 *  is. */
interface Chain {
  readonly issue: string;
  readonly node: string;
  readonly acts: Act[];
  /** The last move or placing of the chain the server took (`TakenMove`), until `advance` reads
   *  whether Graph's read as the cache holds it shows its place (`shownOn`). The chain reads for
   *  that place before planning its next act or refreshing the outlines; `advance` clears it
   *  where that read shows the place, where it names no next page, or where no read is held, and
   *  `readToPlace` clears it where a page is refused. */
  place: TakenMove | undefined;
  /** Whether a move or placing of the chain was taken, or a delete whose answer takes every node
   *  of the held subtree: what marks the outline reads stale once the chain is empty
   *  (`markOutlinesStale`). */
  marks: boolean;
  /** Whether a delete of the chain was taken whose held subtree holds a node Dispatch keeps or
   *  another count (`keptUnderDelete`), a move or placing landed with no answer, or an act was
   *  refused with an answer that says the tree is stale: what reads the outline reads again once
   *  the chain is empty (`readOutlinesAgain`). */
  reads: boolean;
}

/** What the act whose turn it is does. */
type Next =
  | { readonly kind: "send"; readonly send: () => void }
  | { readonly kind: "read_next" }
  | { readonly kind: "drop"; readonly reason: GreyReason | undefined };

/** A container a refusal names: its row's read id, its kind and its first line. */
interface Container {
  readonly id: string;
  readonly kind: string;
  readonly line: string;
}

/** The chains and the lines of one client, as `tree-read.ts` keeps the pages out: one for the
 *  app, whichever hook pressed an act. The changes the page draws over Graph's read, the moves
 *  and placings the server took among them, are `pending-changes.ts`'. */
interface NodeWriteState {
  readonly chains: Map<string, Chain>;
  /** The placement sequence rejected by a move's 412, keyed like `chains`. The refusal's
   *  refresh can still be out after the chain has ended. */
  readonly refusedMoves: Map<
    string,
    { readonly seq: NonNullable<TreeAnswerNode["placement_seq"]>; dropped: number }
  >;
  readonly lines: Map<string, ReadonlyMap<string, NodeLine>>;
  /** The last delete of each issue the server refused with the count it takes now (`MovedCount`,
   *  `tellCountMoved`), which the confirm opens again with. */
  readonly moved: Map<string, MovedCount>;
  /** The hooks that hear each change of `lines` and of `moved` (`setLine`, `tellCountMoved`). */
  readonly listeners: Set<() => void>;
}

const states = new WeakMap<QueryClient, NodeWriteState>();

const NO_LINES: ReadonlyMap<string, NodeLine> = new Map();
const TAKEN = { status: "taken" } as const;
const DROPPED = { status: "dropped" } as const;
const FAILED = { status: "failed" } as const;
const READ_NEXT: Next = { kind: "read_next" };
const GONE: Next = { kind: "drop", reason: undefined };

/** `client`'s state, made on its first use. */
function stateOf(client: QueryClient): NodeWriteState {
  let state = states.get(client);
  if (state === undefined) {
    state = {
      chains: new Map(),
      lines: new Map(),
      listeners: new Set(),
      moved: new Map(),
      refusedMoves: new Map(),
    };
    states.set(client, state);
  }
  return state;
}

/**
 * The line a row draws for a write that did not go (R8), from what the write store holds of it:
 * an `ApiError`, a `NetworkError`, a `RequestTimeoutError`, or any other error. Each refusal code
 * whose words the page holds (`ANSWER_LINES`, `refused_` and the code in lower case) draws them;
 * any other code, a 5xx and no answer draw the line that the change was not made, with the code
 * in brackets where there is one, and a press on it tries the act again. A
 * `409 CONTAINER_WOULD_EMPTY` names the container by its kind and its first line, with its read
 * id to link to, where `context`'s held read shows the node's parent as a list item or a callout,
 * and else quotes the server's message after the code's words; either line then names the code in
 * brackets, as the fallback line does (`codeNote`).
 */
export function refusalLine(error: unknown, context?: RefusalContext): RefusalLine {
  const code = error instanceof ApiError && error.status < 500 ? error.code : undefined;
  const words = code === undefined ? undefined : wordsOf(code);
  if (!(error instanceof ApiError) || words === undefined) return notMade(error);
  const gone = error.status === NOT_FOUND_STATUS || code === NODE_GONE;
  const reads = gone || error.status === PRECONDITION_FAILED_STATUS;
  if (code !== CONTAINER_WOULD_EMPTY) return { gone, reads, retry: false, text: words };
  const container = context === undefined ? undefined : containerOf(context);
  const note = codeNote(code);
  if (container === undefined) {
    return { gone, reads, retry: false, text: `${words} “${error.message}” ${note}` };
  }
  const text = `${ANSWER_LINES.container_empties} ${container.kind}, ${container.line} ${note}`;
  return { container: container.id, gone, reads, retry: false, text };
}

/** The page's words of refusal `code`, or undefined where it holds none. */
function wordsOf(code: string): string | undefined {
  const key = `refused_${code.toLowerCase()}`;
  return Object.hasOwn(WORDS, key) ? WORDS[key] : undefined;
}

/** The fallback line: the change was not made, with the code where the refusal names one. */
function notMade(error: unknown): RefusalLine {
  const code = error instanceof ApiError ? error.code : undefined;
  const text =
    code === undefined || code === ""
      ? ANSWER_LINES.not_made
      : `${ANSWER_LINES.not_made} ${codeNote(code)}`;
  return { gone: false, reads: false, retry: true, text };
}

/** `code` in brackets after the page's word for a code: every line that names the code of a
 *  refusal names it in this one form, so a reader finds it the same way on each. */
function codeNote(code: string): string {
  return `(${ANSWER_LINES.not_made_code} ${code})`;
}

/** The container the held read shows the node under, as a container refusal names it; undefined
 *  where the parent is no list item and no callout, or the read gives no first line of it. */
function containerOf({ held, node }: RefusalContext): Container | undefined {
  const parent = held.nodes?.find((each) => each.id === node)?.parent;
  if (parent === undefined || parent === null || parent.first_line === "") return undefined;
  const top = topBlockOf(held.nodes?.find((each) => each.id === parent.id)) ?? "";
  const kind = Object.hasOwn(CONTAINER_KINDS, top) ? CONTAINER_KINDS[top] : undefined;
  return kind === undefined ? undefined : { id: parent.id, kind, line: parent.first_line };
}

/** The type of the first block of `node`'s text (`text_tree`), or undefined. */
function topBlockOf(node: TreeAnswerNode | undefined): string | undefined {
  const content = node?.text_tree?.content;
  if (!Array.isArray(content)) return undefined;
  const blocks: readonly { readonly type?: unknown }[] = content;
  const type = blocks[0]?.type;
  return typeof type === "string" ? type : undefined;
}

/** The `DELETE` of the node of read id `node` with `query`, as the contract types it. A node R2
 *  admits is a block, which the route names by its read id. */
function deleteRequest(key: string, node: string, query: DeleteQuery): WriteRequest<NodeDeleted> {
  const params = { id: node, key };
  return {
    ...writeRequest("delete", NODE_ROUTE, params),
    path: routeUrl(NODE_ROUTE, params, query),
  };
}

/** `request` under the node's `placement_seq` as the held read holds it (`withIfMatch`); with no
 *  precondition where the read gives it none, which the route refuses with words of its own. */
function placed<T>(request: WriteRequest<T>, node: TreeAnswerNode): WriteRequest<T> {
  const seq = node.placement_seq;
  return seq === null || seq === undefined ? request : withIfMatch(request, seq);
}

/**
 * The delete's dry run of the node of read id `node` (R6): `DELETE ?dry_run=true` with
 * `api.send`, outside the write store, so it is kept nowhere, holds no tree read and shows in no
 * write line. It sends no `If-Match`, goes under a key of its own, which a `DELETE` never sends,
 * and gives up after the read deadline. Once `signal` aborts - the menu closed - it rejects with
 * the signal's reason, and an answer that comes later is dropped.
 */
export function dryRunDelete(
  key: string,
  node: string,
  signal?: AbortSignal
): Promise<NodeDeleted> {
  if (signal?.aborted === true) return Promise.reject(signal.reason);
  const answer = api.send(deleteRequest(key, node, { dry_run: true }), {
    deadlineMs: REQUEST_DEADLINE_MS,
    key: newSendKey(),
  });
  if (signal === undefined) return answer;
  const { promise, reject, resolve } = Promise.withResolvers<NodeDeleted>();
  const drop = () => reject(signal.reason);
  signal.addEventListener("abort", drop, { once: true });
  void answer.then(resolve, reject).finally(() => signal.removeEventListener("abort", drop));
  return promise;
}

/** Graph's outline read of `issue` as the cache holds it: the server's answers alone, each page
 *  read merged; no act of this file writes a node's place into it. */
export function serverRead(client: QueryClient, issue: string): TreeAnswer | undefined {
  return client.getQueryData<TreeAnswer>(outlineQuery(issue, "graph").queryKey);
}

/** Graph's held outline read of `issue`, which each act plans on at its turn: the server's
 *  (`serverRead`) with each move and placing the server took since that read began written over
 *  it, and each node it took out or said is gone since then cut out of it (`projected`). */
export function heldRead(client: QueryClient, issue: string): TreeAnswer | undefined {
  const server = serverRead(client, issue);
  return server === undefined ? undefined : projected(server, changesOf(client, issue).taken);
}

/** Graph's outline read of `issue` as the page draws it: the held read (`heldRead`) with each
 *  change pressed and not answered yet drawn over it, at the place its body asks for
 *  (`drawnOver`); the held read itself where none is pending. The outline, the node menu and the
 *  editor's keys read it. */
export function drawnRead(client: QueryClient, issue: string): TreeAnswer | undefined {
  const server = serverRead(client, issue);
  return server === undefined ? undefined : drawnOver(server, changesOf(client, issue));
}

/** What a verdict of a node of an issue is planned on, the chain's and the menu's alike
 *  (`placement.ts`' `PlacementInput`): the read it is planned on (`held`), the nodes whose
 *  children may go on past the loaded pages as the server's walk stands them (`open`), whether a
 *  move left the node right after a sibling past those pages (`placeUnread`), and the nodes whose
 *  latest move the server's read does not show while it names a next page (`unshown`). */
export type Planning = Pick<PlacementInput, "held" | "open" | "placeUnread" | "unshown">;

/** The planning of the node of read id `node` of `issue` (`Planning`) on the held read, from
 *  Graph's read as `client`'s cache holds it, read once, and the issue's taken moves and
 *  placings; undefined where no read is held. `nextOf` plans each act on it at its turn. */
export function planningOf(client: QueryClient, issue: string, node: string): Planning | undefined {
  const server = serverRead(client, issue);
  if (server === undefined) return undefined;
  const { taken } = changesOf(client, issue);
  // Only a read that names a next page has places past its pages to read for.
  const reading =
    nextTreeCursor(server) === undefined || taken.length === 0
      ? undefined
      : readingOf(server, taken);
  return {
    held: projected(server, taken),
    open: openOf(server),
    placeUnread: reading !== undefined && unreadPlace(reading, node),
    unshown: reading?.unshown ?? NO_IDS,
  };
}

/** The planning of the node of read id `node` of `issue` (`Planning`) on the read the page draws
 *  (`drawnRead`), as `planningOf` makes it on the held read, each pending change of the issue
 *  read as a taken move written over it at the place its body asks for. The node menu's verdicts
 *  and the editor's keys plan on it (`row-edits.tsx`' `verdictsFor`), and so does a move's press
 *  (`pressMove`), so a move pressed before the one before it answers goes from where that one is
 *  drawn. */
export function drawnPlanningOf(
  client: QueryClient,
  issue: string,
  node: string
): Planning | undefined {
  const changes = changesOf(client, issue);
  if (changes.pending.length === 0) return planningOf(client, issue, node);
  const server = serverRead(client, issue);
  return server === undefined ? undefined : planningOver(server, changes, node);
}

/** The planning of the node of read id `node` (`Planning`) on `server`, Graph's read as the cache
 *  holds it, with `changes`, some pending among them, drawn over it (`drawingOf`, which keeps the
 *  drawing where `keep` holds). */
function planningOver(
  server: TreeAnswer,
  changes: IssueChanges,
  node: string,
  keep = true
): Planning {
  const drawing = drawingOf(server, changes, keep);
  // Only a read that names a next page has places past its pages to read for.
  const paged = nextTreeCursor(server) !== undefined;
  return {
    held: drawing.read,
    open: openOf(server),
    placeUnread: paged && unreadPlace(drawing, node),
    unshown: paged ? drawing.unshown : NO_IDS,
  };
}

/**
 * Reads each outline read of `issue` the cache holds again, once, its loaded pages and older
 * comment pages included (`readTree`), and marks it stale: each of `outlines`, both by default. A
 * read a write of the issue holds (`subscribeTreeFreshness`, which leaves it no enabled observer)
 * is only marked: the hold owes it, and reads it once the last write settles. The scheduler reads
 * an observed outline after any older request settles, so that request's answer cannot pay for
 * the refresh.
 */
export function readOutlinesAgain(
  client: QueryClient,
  issue: string,
  outlines: readonly Outline[] = OUTLINES
): void {
  const cache = client.getQueryCache();
  for (const outline of outlines) {
    const options = outlineQuery(issue, outline);
    const { queryKey } = options;
    const query = cache.find({ exact: true, queryKey });
    if (query === undefined) continue;
    void client.invalidateQueries({ exact: true, queryKey, refetchType: "none" });
    if (query.isActive()) refreshQueries(client, [{ exact: true, queryKey }]);
    else if (!query.isDisabled()) void client.fetchQuery(options).catch(() => undefined);
  }
}

/**
 * Marks stale Conversation's outline read of `issue` and each view of the issue, at each version
 * it is read at, and reads none of them: what a taken move leaves owed (this issue's R3). Graph's
 * read and the Decisions read stay as they are: the answers are drawn over Graph's, and a move
 * changes nothing the Decisions read answers. While a write of the issue holds them
 * (`subscribeTreeFreshness`), as each is held from a move's going out until a microtask after its
 * answer, the hold reads at its end, once, each one marked that the page draws then, and TanStack
 * reads each other one when a view next draws it, which its mark asks for. One the page draws
 * that no write holds is read now, once (`refreshQueries`).
 */
export function markOutlinesStale(client: QueryClient, issue: string): void {
  const marked = [
    { exact: true, queryKey: outlineQuery(issue, "conversation").queryKey },
    ...TREE_FILTERS.map((filter) => ({ exact: false, queryKey: viewKey(issue, filter) })),
  ];
  const cache = client.getQueryCache();
  const drawn: RefreshTarget[] = [];
  for (const { exact, queryKey } of marked) {
    void client.invalidateQueries({ exact, queryKey, refetchType: "none" });
    for (const query of cache.findAll({ exact, queryKey })) {
      if (query.isActive()) drawn.push({ exact: true, queryKey: query.queryKey });
    }
  }
  if (drawn.length > 0) refreshQueries(client, drawn);
}

/**
 * R7's re-read after a write of the room that was taken (R5's retype of the node of read id
 * `node`), which sent no request and so ends no chain: each outline read of `issue` is read again
 * once (`readOutlinesAgain`), now where no act of the node waits in its chain, else once that
 * chain is empty, as its own taken acts are.
 */
export function readAfterRoomWrite(client: QueryClient, issue: string, node: string): void {
  const chain = stateOf(client).chains.get(hashKey([issue, node]));
  if (chain === undefined) readOutlinesAgain(client, issue);
  else chain.reads = true;
}

/** Whether `node` is one of the read's context nodes that end a page: a context node under no
 *  parent. */
function endsPage(node: TreeAnswerNode): boolean {
  return node.role === "context" && node.parent === null;
}

/** The index after the subtree of `nodes[at]` in the walk: past the last node after it that
 *  stands under it, as every parent comes before its children, a context node under a node of the
 *  subtree too, such as a comment on a block's text. On a read of several pages the subtree can go
 *  on to the next page, past the read's context nodes under no parent that end each page
 *  (`endsPage`), which are no part of it; the subtree ends at the first other node. */
function subtreeEnd(nodes: readonly TreeAnswerNode[], at: number): number {
  const inside = new Set([nodes[at]?.id]);
  let end = at + 1;
  for (let next = at + 1; next < nodes.length; next += 1) {
    const node = nodes[next];
    if (node === undefined) break;
    if (endsPage(node)) continue;
    if (node.parent === null || !inside.has(node.parent.id)) break;
    inside.add(node.id);
    end = next + 1;
  }
  return end;
}

/** The subtree of `nodes[at]`, on every page it stands on (`subtreeEnd`), and `nodes` without it:
 *  the read's context nodes under no parent that end a page inside the subtree's run (`endsPage`)
 *  stay where they stand, and a context node under a node of the subtree is part of it. */
function cutSubtree(
  nodes: readonly TreeAnswerNode[],
  at: number
): { readonly rest: TreeAnswerNode[]; readonly subtree: TreeAnswerNode[] } {
  const end = subtreeEnd(nodes, at);
  const run = nodes.slice(at, end);
  const context = run.filter(endsPage);
  return {
    rest: [...nodes.slice(0, at), ...context, ...nodes.slice(end)],
    subtree: run.filter((node) => !endsPage(node)),
  };
}

/** The subtree of the node of read id `node` on `read`, on every page it stands on
 *  (`cutSubtree`); undefined where `read` holds no such node. */
function heldSubtree(read: TreeAnswer | undefined, node: string): TreeAnswerNode[] | undefined {
  const nodes = read?.nodes ?? [];
  const at = nodes.findIndex((each) => each.id === node);
  return at < 0 ? undefined : cutSubtree(nodes, at).subtree;
}

/** The kinds of node a delete takes nothing of, nor of what stands under one, as the tree read
 *  names them (the tree model's R7; the server's `keptKinds`, `node_delete.go`): an ask and its
 *  blocks, a comment, a message and their blocks - another writer's words -, an issue - another
 *  issue -, and a document and its version, each with a route of its own. */
const KEPT_KINDS: Readonly<Record<string, true>> = {
  artifact: true,
  ask: true,
  ask_block: true,
  comment: true,
  comment_block: true,
  issue: true,
  message: true,
  message_block: true,
  version: true,
};

/** Whether a delete of a node above `node` keeps it, with what stands under it: a node of
 *  `KEPT_KINDS`, or an `:::ask` block, a block the read gives the ask's supertag. */
function keptByDispatch(node: TreeAnswerNode): boolean {
  return Object.hasOwn(KEPT_KINDS, node.kind) || (node.kind === "block" && node.supertag === "ask");
}

/**
 * Whether a taken delete of the node of read id `node`, confirmed for `count` nodes, leaves a tree
 * the page cannot draw from its answer alone, and so reads the loaded pages once (this issue's R3,
 * its Design's "Delete"): where `held`'s subtree of the node, on every page it stands on
 * (`cutSubtree`), holds a node Dispatch keeps (`keptByDispatch`), which it hangs by rules it alone
 * holds, or a node of another issue - a child issue's check -, which the dry run does not count; or
 * where that subtree's nodes that are not context are not `count` nodes, as where it goes on past
 * the loaded pages. Also where `held` holds no such node. Where none of these holds, the answer
 * takes each node the page draws of the subtree, and the cut drawn at the press is the tree.
 */
export function keptUnderDelete(held: TreeAnswer, node: string, count: number): boolean {
  const subtree = heldSubtree(held, node);
  if (subtree === undefined) return true;
  const counted = subtree.filter((each) => each.role !== "context");
  return (
    counted.length !== count ||
    subtree.some(
      (each) => keptByDispatch(each) || (each.issue !== undefined && each.issue !== held.issue)
    )
  );
}

/**
 * `read`'s nodes with the node of read id `node` cut out as its delete takes it (this issue's R1,
 * its Design's "Delete"): its whole subtree, on every page it stands on (`cutSubtree`), but each
 * node Dispatch keeps (`keptByDispatch`) with what stands under it, which stays drawn under the
 * node's parent, at the node's place, in the walk's order, until a read of the server draws it
 * where Dispatch hangs it. `read`'s nodes as they are where it holds no such node.
 */
function cutForDelete(read: TreeAnswer, node: string): TreeAnswerNode[] {
  const nodes = read.nodes ?? [];
  const at = nodes.findIndex((each) => each.id === node);
  const own = nodes[at];
  if (own === undefined) return nodes;
  const { rest, subtree } = cutSubtree(nodes, at);
  const kept = new Set<string>();
  const lifted = subtree.slice(1).flatMap((each) => {
    const under = each.parent !== null && kept.has(each.parent.id);
    if (!under && !keptByDispatch(each)) return [];
    kept.add(each.id);
    return [under ? each : { ...each, parent: own.parent }];
  });
  return [...rest.slice(0, at), ...lifted, ...rest.slice(at)];
}

/** The parent reference the read gives `parent` on a node under it; where it holds none, one made
 *  of the parent's own fields (`parentRefOf`). */
function parentRef(
  nodes: readonly TreeAnswerNode[],
  parent: TreeAnswerNode
): NonNullable<TreeAnswerNode["parent"]> {
  const held = nodes.find((each) => each.parent?.id === parent.id)?.parent;
  if (held !== undefined && held !== null) return held;
  return parentRefOf(parent);
}

/** The parent reference of a node under `parent`, made of the parent's own fields, with no first
 *  line, which the read gives only on a child. */
export function parentRefOf(parent: TreeAnswerNode): NonNullable<TreeAnswerNode["parent"]> {
  const { id, issue, kind, supertag } = parent;
  return { first_line: "", id, kind, supertag, ...(issue === undefined ? {} : { issue }) };
}

/** The index in `nodes`, the held read's nodes with a moved subtree cut out, that subtree goes to
 *  under the parent at `nodes[from]`, at `place`, among all of the parent's children on every page
 *  (`placement.ts`' `siblingPlace`): right after the subtree of the child the place follows,
 *  wherever that child stands, or right before the child the place stands before. Where it stands
 *  before no child `nodes` holds, it is the place past the loaded pages: right after the subtree
 *  of the parent's last child that `nodes` holds, and right after the parent alone where it holds
 *  none. That is not always where the parent's own subtree seems to end (`subtreeEnd`): a node
 *  whose parent no page holds - a reply of the newest comment page whose head comment stands on
 *  an older one, which the walk stands where it stands that head, among the issue's posts - ends
 *  that subtree there, before the parent's later children. */
function placeIn(nodes: readonly TreeAnswerNode[], from: number, place: SiblingPlace): number {
  if (place.kind === "after") return subtreeEnd(nodes, nodes.indexOf(place.child));
  if (place.child !== undefined) return nodes.indexOf(place.child);
  const parent = nodes[from]?.id;
  let last = nodes.length - 1;
  while (last > from && nodes[last]?.parent?.id !== parent) last -= 1;
  return subtreeEnd(nodes, last);
}

/** A change the page writes at a place over Graph's read: the read id of its node (`node`), and
 *  the place its answer and its body name (`TakenPlace`) - the server's answer for a move or
 *  placing it took (`TakenMove`), with its `placement_seq`; none for a move drawn before its
 *  answer (`PendingMove`) or a write that landed with none to give, which stands at the place its
 *  body asked for with the `placement_seq` the read gives it. A new row's placing carries its node
 *  as the prose read gave it (`held`), written at its place where Graph's read does not hold it. */
interface Placed extends TakenPlace {
  readonly kind: "place";
  readonly answer: NodeMoved | null;
  readonly node: string;
  readonly held?: TreeAnswerNode;
}

/** A node the page cuts out of Graph's read (`cutForDelete`): one the server holds no more
 *  (`TakenCut`), or one whose delete is pressed and not answered yet (`PendingCut`). */
interface Cut {
  readonly kind: "cut";
  readonly node: string;
}

/** A change the page writes over Graph's read, at a place or as a cut. */
type Written = Placed | Cut;

/** `change`, pressed and not answered yet, as the page writes it over the held read: a move or a
 *  placing at the place its body asks for, a delete as its cut. */
function pendingWritten(change: PendingChange): Written {
  if (change.kind === "cut") return change;
  const { body, held, node } = change;
  return { answer: null, body, kind: "place", node, ...(held === undefined ? {} : { held }) };
}

/** The read ids `withoutStaleCopies` reads `server` without the earlier copy of: the node of each
 *  of `entries` written at a place, and the issue's memo `server` holds beside it (`placement.ts`'
 *  `memoIn`), which a page read after the node moved before it or past it holds again where the
 *  walk stands it. A node cut out stands nowhere again. */
function movedIds(server: TreeAnswer, entries: readonly Written[]): ReadonlySet<string> {
  const ids = new Set<string>();
  for (const { kind, node } of entries) {
    if (kind === "cut" || ids.has(node)) continue;
    ids.add(node);
    const memo = memoIn(server, node);
    if (memo !== undefined) ids.add(memo.id);
  }
  return ids;
}

/**
 * `server`, Graph's read as the cache holds it, without the earlier copy of each node of `ids`
 * that it holds twice: the subtree of the node's first place (`cutSubtree`), where a page read
 * after a move holds the node again, where the server's walk stands it then. The ids held
 * twice are read before the first cut, and the first copy of each is cut where it is still held
 * twice once the cuts before it are made, so a copy that stands inside another's first copy goes
 * with it, whatever the order of `ids`. The read's context nodes that end a page stay
 * (`endsPage`). `server` itself where it holds no such copy; no other node held twice is touched:
 * a node placed in two places is held twice.
 */
function withoutStaleCopies(server: TreeAnswer, ids: ReadonlySet<string>): TreeAnswer {
  const all = server.nodes ?? [];
  const seen = new Set<string>();
  const twice = new Set<string>();
  for (const { id } of all) {
    if (!ids.has(id)) continue;
    if (seen.has(id)) twice.add(id);
    else seen.add(id);
  }
  if (twice.size === 0) return server;
  let nodes = all;
  for (const id of twice) {
    const first = nodes.findIndex((each) => each.id === id);
    if (first < 0 || !nodes.some((each, at) => at > first && each.id === id)) continue;
    nodes = cutSubtree(nodes, first).rest;
  }
  return { ...server, nodes };
}

/** Whether `fresh`, the server's read without stale copies (`withoutStaleCopies`), shows the place
 *  of `entry`: it holds the parent the answer names, or the body where there is no answer, and the
 *  node - or, for a new row's node that read does not hold, the node as the prose read gave it:
 *  its placing's own (`Placed.held`), or, for a move of it after that placing, the node where the
 *  earlier entries put it on `drawn` - and shows the place among that parent's children
 *  (`placement.ts`' `siblingPlace`), with no node of `unshown` as the child the place stands after
 *  or as the memo, and the child an `after` names looked up on `drawn`, `fresh` with the earlier
 *  entries written over it. */
function placeShown(
  fresh: TreeAnswer,
  drawn: TreeAnswer,
  entry: Placed,
  unshown: ReadonlySet<string>
): boolean {
  const nodes = fresh.nodes ?? [];
  const own =
    nodes.find((each) => each.id === entry.node) ??
    entry.held ??
    drawn.nodes?.find((each) => each.id === entry.node);
  const under = nodes.find((each) => names(each, (entry.answer ?? entry.body).parent));
  if (own === undefined || under === undefined) return false;
  return siblingPlace(fresh, under.id, own, entry, unshown, drawn).shown;
}

/**
 * What the page reads of `entries`, changes of an issue in the order they are written - its taken
 * entries, then, for the read it draws, its pending changes - on one read of the server, without
 * the stale copies of their nodes (`fresh`, `withoutStaleCopies`): by each entry's index, whether
 * that read shows its place (`shown`, `placeShown`), with no node whose latest entry before it the
 * read does not show as evidence, a cut shown, since it names no place; that read with each entry
 * written over it in order (`read`, `movedIn`, `cutForDelete`); and the nodes whose latest entry
 * the read does not show (`unshown`).
 */
interface Reading {
  readonly entries: readonly Written[];
  readonly fresh: TreeAnswer;
  readonly read: TreeAnswer;
  readonly shown: readonly boolean[];
  readonly unshown: ReadonlySet<string>;
}

/** The last reading made of each read of the server (`readingOf`): of the taken entries alone. */
const readings = new WeakMap<TreeAnswer, Reading>();

/** The last drawing made of each read of the server (`drawingOf`), with the record of the issue's
 *  changes it was made of. */
const drawings = new WeakMap<TreeAnswer, Reading & { readonly changes: IssueChanges }>();

/** `from`'s read and its nodes that the server's read does not show, with each of `entries`
 *  written over that read in order (`Reading`), each judged on `fresh`, the server's read without
 *  stale copies. The read is `from`'s own where no entry changed a node. */
function writeOver(
  fresh: TreeAnswer,
  from: Pick<Reading, "read" | "unshown">,
  entries: readonly Written[]
): Pick<Reading, "read" | "shown" | "unshown"> {
  let { read } = from;
  const unshown = new Set(from.unshown);
  const shown = entries.map((entry) => {
    const flag = entry.kind === "cut" || placeShown(fresh, read, entry, unshown);
    const nodes =
      entry.kind === "cut" ? cutForDelete(read, entry.node) : movedIn(read, entry, flag);
    if (nodes !== read.nodes) read = { ...fresh, nodes };
    if (flag) unshown.delete(entry.node);
    else unshown.add(entry.node);
    return flag;
  });
  return { read, shown, unshown };
}

/** The reading of `taken` on `server` (`Reading`): the same one for the same server read and the
 *  same list of entries. A node is no evidence of a later entry's place only while the server's
 *  read does not show its own latest entry (`unshown`). The child an entry names as `after` is
 *  looked up on the read with the earlier entries written over it, where a shown entry may have
 *  put it under another parent; whether the parent's children may go on, and each proof of a
 *  place before a child, are read on the server's read (`placeShown`). `read` is the server's read
 *  without stale copies itself where no entry changed a node. */
function readingOf(server: TreeAnswer, taken: readonly TakenEntry[]): Reading {
  const kept = readings.get(server);
  if (kept?.entries === taken) return kept;
  const fresh = withoutStaleCopies(server, movedIds(server, taken));
  const reading = {
    entries: taken,
    fresh,
    ...writeOver(fresh, { read: fresh, unshown: NO_IDS }, taken),
  };
  readings.set(server, reading);
  return reading;
}

/** The reading of `changes`, an issue's taken entries and then its pending changes, on `server`
 *  (`Reading`), whose `read` is the read the page draws: the same one for the same server read and
 *  the same record of changes. Where the pending changes cut no other copy of a node than the
 *  taken ones did, it goes on from the reading of the taken entries (`readingOf`), the held read,
 *  writing the pending changes alone. The drawing is kept for `server` where `keep` holds: a
 *  drawing of part of an issue's changes (`replanProvisional`) is not, so it leaves the issue's
 *  own drawing kept. */
function drawingOf(server: TreeAnswer, changes: IssueChanges, keep = true): Reading {
  const kept = drawings.get(server);
  if (kept?.changes === changes) return kept;
  const reading = readingOf(server, changes.taken);
  const pending = changes.pending.map(pendingWritten);
  const entries = [...changes.taken, ...pending];
  const fresh = withoutStaleCopies(server, movedIds(server, entries));
  const goesOn = fresh === reading.fresh;
  const steps = goesOn
    ? writeOver(fresh, reading, pending)
    : writeOver(fresh, { read: fresh, unshown: NO_IDS }, entries);
  const shown = goesOn ? [...reading.shown, ...steps.shown] : steps.shown;
  const drawing = { changes, entries, fresh, read: steps.read, shown, unshown: steps.unshown };
  if (keep) drawings.set(server, drawing);
  return drawing;
}

/** `server`, Graph's read as the cache holds it, as the page draws it with `changes` over it: the
 *  held read (`projected`) itself where no change is pending, so a read drawn with none pending is
 *  one object with the held read, and the drawing's read otherwise (`drawingOf`). */
function drawnOver(server: TreeAnswer, changes: IssueChanges): TreeAnswer {
  return changes.pending.length === 0
    ? projected(server, changes.taken)
    : drawingOf(server, changes).read;
}

/** Whether `server`, Graph's read as the cache holds it, shows the place of `entry`: its flag in
 *  the reading of `taken`, the issue's taken entries (`readingOf`). Where `taken` no longer holds
 *  `entry`, a read of the server that began after it was taken has answered
 *  (`pending-changes.ts`' `trustServerReads`): that read stands the node where the server's walk
 *  stands it, but it reads only as many pages as were loaded before it (`readTree`), so it shows
 *  the place where it holds the node, and where it holds the node on no page the chain reads on
 *  for its place. */
function shownOn(server: TreeAnswer, entry: TakenMove, taken: readonly TakenEntry[]): boolean {
  const at = taken.indexOf(entry);
  if (at < 0) return (server.nodes ?? []).some((each) => each.id === entry.node);
  return readingOf(server, taken).shown[at] === true;
}

/** Whether the server named `memo`, the callout `placement.ts` reads as the issue's memo
 *  (`SiblingPlace`'s `memo`), its memo: whether `read` stands it first among the children of
 *  `issue`, the issue's node. The server's walk names a memo only where the first of the issue's
 *  ordered children is a callout (`memoFirst`, `docs/query_record.go`), and its tree read then
 *  leads the issue's children with it (`leadClass`, `api/issue_tree_read.go`); a callout the read
 *  holds at its rank, after another child, is no memo to the server. */
function namedMemo(read: TreeAnswer, issue: TreeAnswerNode, memo: TreeAnswerNode): boolean {
  const first = (read.nodes ?? []).find(
    (each) => each.role !== "context" && each.state !== "gone" && each.parent?.id === issue.id
  );
  return first?.id === memo.id;
}

/**
 * `read`'s nodes with `entry`, a change of its node, written over them: the node's whole subtree,
 * on every page it stands on (`cutSubtree`), under the parent the answer names, or the body where
 * there is no answer, among all of that parent's children the pages hold, at the place
 * `placement.ts`' `siblingPlace` gives (`placeIn`), in the walk's order, so each later entry reads
 * it there, and the node's `placement_seq` the answer's, where there is one. The place is read on
 * `read` as it stands, the node set aside where it stands there. The issue's memo, where that
 * parent holds one (`SiblingPlace`'s `memo`), goes where the server's walk then stands it: right
 * after the node's subtree where the place stands before it by rank and `shown` says the server's
 * read shows the place, whether the server named it or not, since the server then stands the
 * callout after the node by rank; first among the issue's children otherwise, but only where the
 * server named it its memo (`namedMemo`). A callout `read` holds at its rank, after another child,
 * the server did not name, and it stays where it stands then. Where `read` holds no such node its
 * nodes are answered as they are, but for a new row's placing, whose node as the prose read gave
 * it (`Placed.held`) is put there alone. Where it holds no such parent but the node's parent there
 * stands under it - an Outdent from under a reply whose head comment stands on an older comment
 * page - the node goes under that parent all the same, right after the subtree of the node it left:
 * the tree read stands a node whose parent no page holds where the read stands it, as it stands
 * that reply (`tree-nodes.ts`' `walkOf`). Where it holds no such parent otherwise, the node keeps
 * its place and takes the answer's `placement_seq` alone, and a node it does not hold is put
 * nowhere.
 */
function movedIn(read: TreeAnswer, entry: Placed, shown: boolean): TreeAnswerNode[] {
  const { answer } = entry;
  const nodes = read.nodes ?? [];
  const at = nodes.findIndex((each) => each.id === entry.node);
  const own = nodes[at] ?? entry.held;
  if (own === undefined) return nodes;
  const renewed = answer === null ? own : { ...own, placement_seq: answer.placement_seq };
  const { rest, subtree } = at < 0 ? { rest: nodes, subtree: [own] } : cutSubtree(nodes, at);
  const address = (answer ?? entry.body).parent;
  const from = rest.findIndex((each) => names(each, address));
  const parent = rest[from];
  if (parent === undefined) {
    const left = rest.findIndex((each) => each.id === own.parent?.id);
    const above = rest[left]?.parent ?? null;
    if (above !== null && names(above, address)) {
      const to = subtreeEnd(rest, left);
      const top = { ...renewed, parent: above };
      return [...rest.slice(0, to), top, ...subtree.slice(1), ...rest.slice(to)];
    }
    if (at < 0 || renewed === own) return nodes;
    return [...nodes.slice(0, at), renewed, ...nodes.slice(at + 1)];
  }
  const ref = own.parent?.id === parent.id ? own.parent : parentRef(rest, parent);
  const place = siblingPlace(read, parent.id, own, entry);
  const to = placeIn(rest, from, place);
  const top = { ...renewed, parent: ref };
  const moved = [...rest.slice(0, to), top, ...subtree.slice(1), ...rest.slice(to)];
  const { memo } = place;
  const first = memo !== undefined && (memo.first || !shown);
  if (memo === undefined || (first && !namedMemo(read, parent, memo.node))) return moved;
  const cut = cutSubtree(moved, moved.indexOf(memo.node));
  const end = first ? cut.rest.indexOf(parent) + 1 : subtreeEnd(cut.rest, cut.rest.indexOf(top));
  return [...cut.rest.slice(0, end), ...cut.subtree, ...cut.rest.slice(end)];
}

/** `read` with `node`, a new row's, standing at the place `body` asks for, as a move drawn before
 *  its answer stands (`movedIn`): moved there where `read` holds it, put there where it does not.
 *  `read` itself where it holds no parent the body names. The new rows draw their nodes in the read
 *  the node menu's verdicts read so (`new-rows.ts`' `heldWithNewRows`). */
export function withNodeAt(read: TreeAnswer, node: TreeAnswerNode, body: MoveBody): TreeAnswer {
  const entry: Placed = { answer: null, body, held: node, kind: "place", node: node.id };
  const nodes = movedIn(read, entry, true);
  return nodes === read.nodes ? read : { ...read, nodes };
}

/** `server`, Graph's read as the cache holds it, with `taken`, what the server took since that
 *  read began, written over it (`Reading.read`): the held read, which each act plans on at its
 *  turn, the same read for the same server read and the same list of entries, and `server` itself
 *  where `taken` holds none. */
function projected(server: TreeAnswer, taken: readonly TakenEntry[]): TreeAnswer {
  return taken.length === 0 ? server : readingOf(server, taken).read;
}

/** Whether, in `reading`, the reading of an issue's changes on a read of the server that names a
 *  next page, the latest entry that moved the node of read id `node` stands at a place that read
 *  does not show, right after a sibling that no node of the read the page draws names - one past
 *  the loaded pages - or, with no answer, last in its band (`PlacementInput.placeUnread`): the
 *  node is drawn at the place its body asked for, which says nothing of its siblings past those
 *  pages, so a move that names a sibling reads the next page first (R4). A node cut out stands at
 *  no place. */
function unreadPlace({ entries, read, shown }: Reading, node: string): boolean {
  for (let at = entries.length - 1; at >= 0; at -= 1) {
    const entry = entries[at];
    if (entry?.node !== node) continue;
    if (entry.kind === "cut") return false;
    const after = entry.answer === null ? entry.body.after : entry.answer.after;
    if (after === null || shown[at] === true) return false;
    return after === undefined || !(read.nodes ?? []).some((each) => names(each, after));
  }
  return false;
}

/** Sets the line of `node` on `issue`'s rows, or clears it, and tells each hook. A line that says
 *  what the node's line says already - its words, its container and its act made again - changes
 *  nothing, and tells none: a grey key held at an edge sets the same line on each repeat. */
function setLine(
  client: QueryClient,
  issue: string,
  node: string,
  line: NodeLine | undefined
): void {
  const state = stateOf(client);
  const now = state.lines.get(issue) ?? NO_LINES;
  if (line === undefined && !now.has(node)) return;
  const held = now.get(node);
  if (
    held !== undefined &&
    line !== undefined &&
    held.text === line.text &&
    held.container === line.container &&
    held.again === line.again
  ) {
    return;
  }
  const next = new Map(now);
  if (line === undefined) next.delete(node);
  else next.set(node, line);
  state.lines.set(issue, next);
  tell(state);
}

/** Tells each hook of `state` that its lines or its moved counts changed. */
function tell(state: NodeWriteState): void {
  for (const listener of [...state.listeners]) listener();
}

/** Tells each hook of the delete of `node` of `issue` the server refused with the count it takes
 *  now (`MovedCount`), numbered one past the last such refusal, which the confirm opens again
 *  with (`row-edits.tsx`' `useRowEdits`). */
function tellCountMoved(
  client: QueryClient,
  issue: string,
  node: string,
  count: DeleteCountMoved["count"]
): void {
  const state = stateOf(client);
  state.moved.set(issue, { count, node, seq: (state.moved.get(issue)?.seq ?? 0) + 1 });
  tell(state);
}

/** Writes the row's line: `lead`, then how many moves were dropped, where any were. */
function writeLine(
  client: QueryClient,
  { issue, node }: Pick<Chain, "issue" | "node">,
  lead: string | undefined,
  dropped: number,
  extra: Omit<NodeLine, "text"> = {}
): void {
  const count =
    dropped === 0
      ? undefined
      : `${dropped} ${dropped === 1 ? ANSWER_LINES.dropped_move : ANSWER_LINES.dropped_moves}`;
  const text = [lead, count].filter((part) => part !== undefined).join(" ");
  if (text !== "") setLine(client, issue, node, { ...extra, text });
}

/** Takes every move queued in `chain` out of it; its deletes stay. */
function takeMoves(chain: Chain): MoveAct[] {
  const moves = chain.acts.filter((act): act is MoveAct => act.kind === "move");
  const rest = chain.acts.filter((act) => act.kind !== "move");
  chain.acts.splice(0, chain.acts.length, ...rest);
  return moves;
}

/** The ids of the pending changes `acts` draw: each delete's and each placing's, and each move's
 *  that drew one. */
function drawnBy(acts: readonly Act[]): number[] {
  return acts.flatMap((act) => (act.pending === undefined ? [] : [act.pending]));
}

/** The act whose turn it is was refused, sent or not: it ends with `error`'s line, every move
 *  after it is dropped, and the row says why and how many. The refused act's pending change and
 *  each dropped move's leave the drawing in one change of the store, once each outcome is told,
 *  so the rows stand at their held place in the render of the refusal; a later delete stays
 *  queued and drawn, and no other node's change leaves. A refusal that says the node is gone
 *  (`409 NODE_GONE`, 404) cuts the node out of the held read in that same change instead
 *  (`takeCut`), so its rows leave the drawing, or stay out of it, until the read it sends answers:
 *  the server holds no such node. A new row's refused placing (this issue's R2) draws its node, as
 *  the prose read gave it, where the server keeps it, in that same change: under the parent the
 *  prose read names, last in its band - at the end of the issue's own blocks - kept as an answer
 *  with none to give (`takeAnswer`) until a read of the outline that began after it answers. */
function refuse(
  client: QueryClient,
  chain: Chain,
  error: unknown,
  sentMoveSeq?: TreeAnswerNode["placement_seq"]
): void {
  const act = chain.acts.shift();
  if (act === undefined) return;
  const held = heldRead(client, chain.issue);
  const line = refusalLine(error, held === undefined ? undefined : { held, node: chain.node });
  const dropped = takeMoves(chain);
  if (
    sentMoveSeq != null &&
    error instanceof ApiError &&
    error.status === PRECONDITION_FAILED_STATUS &&
    error.code === "PRECONDITION_FAILED"
  ) {
    stateOf(client).refusedMoves.set(hashKey([chain.issue, chain.node]), {
      dropped: dropped.length,
      seq: sentMoveSeq,
    });
  }
  act.done({ line, status: "refused" });
  for (const move of dropped) move.done(DROPPED);
  const drawn = drawnBy([act, ...dropped]);
  const kept = act.kind === "place" && !line.gone ? act.held : undefined;
  if (line.gone) takeCut(client, chain.issue, chain.node, drawn);
  else if (kept?.parent !== undefined && kept.parent !== null) {
    const body = { parent: kept.parent.id };
    takeAnswer(
      client,
      chain.issue,
      { answer: null, body, held: kept, kind: "place", node: chain.node },
      drawn
    );
  } else dropPending(client, chain.issue, drawn);
  if (line.reads) chain.reads = true;
  const again = {
    act:
      act.kind === "move"
        ? () => pressMove(client, chain.issue, chain.node, act)
        : act.kind === "place"
          ? () => placeNode(client, chain.issue, chain.node, act.body, act.entry, act.held)
          : () => pressDelete(client, chain.issue, chain.node, act.count),
    moves: act.kind !== "delete",
  };
  writeLine(client, chain, line.text, dropped.length, {
    ...(line.container === undefined ? {} : { container: line.container }),
    ...(line.retry ? { again } : {}),
  });
}

/** The act whose turn it is goes unsent: its entry is grey for `reason`, or the held read no
 *  longer holds its node (no reason). It and every move after it are dropped, and their pending
 *  changes - a dropped delete's too - leave the drawing in one change of the store; a new row's
 *  placing (`PlaceAct`) answers as a move does. */
function drop(client: QueryClient, chain: Chain, reason: GreyReason | undefined): void {
  const act = chain.acts.shift();
  if (act === undefined) return;
  const moves = takeMoves(chain);
  const dropped = act.kind === "delete" ? moves : [act, ...moves];
  if (act.kind === "delete") act.done(DROPPED);
  const outcome: Extract<MoveOutcome, { readonly status: "dropped" }> =
    reason === undefined ? DROPPED : { reason, status: "dropped" };
  for (const move of dropped) move.done(outcome);
  dropPending(client, chain.issue, drawnBy([act, ...moves]));
  const lead = reason === undefined ? undefined : ANSWER_LINES[reason];
  writeLine(client, chain, lead, dropped.length);
}

/** What the act whose turn it is does, from the node's planning on the held read now
 *  (`planningOf`), with the answers before it written in, so no body goes on a guess. A node the
 *  held read lacks is read for on the next page, but where the server took it out or said it is
 *  gone (`TakenCut`): no page holds it. A new row's placing goes under its node as the prose read
 *  gave it (`PlaceAct.held`), which Graph's read need not hold, else as the held read holds it,
 *  and no page is read for it (this issue's R3). */
function nextOf(client: QueryClient, chain: Chain, act: Act): Next {
  if (act.kind === "place" && act.held !== undefined) {
    const { held } = act;
    return { kind: "send", send: () => sendMove(client, chain, act, act.body, held) };
  }
  const planning = planningOf(client, chain.issue, chain.node);
  if (planning === undefined) return GONE;
  const { held } = planning;
  const node = held.nodes?.find((each) => each.id === chain.node);
  if (node === undefined) {
    const cut = changesOf(client, chain.issue).taken.some(
      (entry) => entry.kind === "cut" && entry.node === chain.node
    );
    return cut || act.kind === "place" || nextTreeCursor(held) === undefined ? GONE : READ_NEXT;
  }
  if (act.kind === "delete") {
    const query = { expected_count: act.count };
    const request = placed(deleteRequest(chain.issue, chain.node, query), node);
    return { kind: "send", send: () => sendDelete(client, chain, act, request) };
  }
  if (act.kind === "place") {
    return { kind: "send", send: () => sendMove(client, chain, act, act.body, node) };
  }
  const verdict = placementOf({
    ...planning,
    closed: act.closed,
    node: chain.node,
    row: act.row,
    unplaced: false,
    zoomRoot: act.zoomRoot,
  })[act.entry];
  switch (verdict.kind) {
    case "grey":
      return { kind: "drop", reason: verdict.reason };
    case "read_next":
      return READ_NEXT;
    case "move":
      return { kind: "send", send: () => sendMove(client, chain, act, verdict.body, node) };
  }
}

/**
 * Reads missing pages up to the last move's place before planning the next act (`readToPlace`):
 * while Graph's read as the cache holds it names a next page and does not show that place
 * (`shownOn`). Drops each act that goes unsent and sends the first that goes, or reads the page
 * that act needs. Each write or page read resumes the chain when it settles. Once the chain is
 * empty, removes it and reads the outlines again where an act asked for that, or marks them stale
 * where a move was taken.
 */
function advance(client: QueryClient, chain: Chain): void {
  if (chain.place !== undefined) {
    const server = serverRead(client, chain.issue);
    const { taken } = changesOf(client, chain.issue);
    if (
      server !== undefined &&
      nextTreeCursor(server) !== undefined &&
      !shownOn(server, chain.place, taken)
    ) {
      readToPlace(client, chain);
      return;
    }
    chain.place = undefined;
  }
  for (let act = chain.acts[0]; act !== undefined; act = chain.acts[0]) {
    try {
      const next = nextOf(client, chain, act);
      if (next.kind === "drop") {
        drop(client, chain, next.reason);
        continue;
      }
      if (next.kind === "send") {
        next.send();
        return;
      }
      void readNextTreePage(client, chain.issue, "graph").then(
        () => advance(client, chain),
        (error: unknown) => {
          refuse(client, chain, error);
          advance(client, chain);
        }
      );
      return;
    } catch (error) {
      // An act no request can be made for from the held read ends as a refused one does.
      refuse(client, chain, error);
    }
  }
  const { chains } = stateOf(client);
  const id = hashKey([chain.issue, chain.node]);
  if (chains.get(id) === chain) chains.delete(id);
  if (chain.reads) readOutlinesAgain(client, chain.issue);
  else if (chain.marks) markOutlinesStale(client, chain.issue);
}

/**
 * Reads the next page of Graph's read of the chain's issue and resumes the chain. The chain reads
 * one page at a time until the read shows the last move's place (`advance`), runs out of pages,
 * or a page is refused. Queued acts wait in the meantime. The page goes into the cache as the
 * server answered it; where it holds the moved node or the issue's memo again, the page draws and
 * plans that copy alone (`withoutStaleCopies`).
 */
function readToPlace(client: QueryClient, chain: Chain): void {
  void readNextTreePage(client, chain.issue, "graph").then(
    () => advance(client, chain),
    () => {
      // Stop looking for this place. The outline refresh still waits for the chain to empty.
      chain.place = undefined;
      advance(client, chain);
    }
  );
}

/** The write of one act of `chain`, as the store makes and keeps it: on the node's own line, its
 *  refusal drawn on the row (`inline`), holding the issue's tree reads while it is out, under
 *  `key`, which its request marks each event it causes with (`marksEvents`, this issue's R6). */
function writeOf<T>(chain: Chain, label: string, request: WriteRequest<T>, key: string) {
  return {
    detail: null,
    inline: true,
    issue: chain.issue,
    key,
    kind: plainWrite,
    label,
    presentation: "indicator",
    request: { ...request, marksEvents: true },
    target: `node:${chain.issue}:${chain.node}`,
  } as const;
}

/** The supertags of the nodes the Decisions read holds (this issue's R3): a question - an ask or
 *  an `:::ask` block -, a decision and a reading. */
const DECISIONS_SUPERTAGS: Readonly<Record<string, true>> = {
  ask: true,
  decision: true,
  reading: true,
};

/**
 * Sends `request`, a change write of `chain` - a move's or a placing's `PATCH`, or a `DELETE` -
 * labelled `label` in the write store (this issue's R6): under a key minted now, the store's key of
 * the write, the same on each attempt of it, which the request marks each event the write causes
 * with (`writeOf`). The key is recorded as the page's own before the write goes
 * (`api/own-writes.ts`), with whether the Decisions read holds or ties one of `nodes`, the change's
 * nodes in `held`, the held read: a question, a decision or a reading, or a node a `shaped` tuple
 * of that read names, a decision's or a question's tie. So an event of the write, which Dispatch
 * can publish before it answers, reads no tree of the issue, nor the Decisions read where that
 * read neither holds nor ties them (R3).
 */
function sendChange<T>(
  client: QueryClient,
  chain: Chain,
  label: string,
  request: WriteRequest<T>,
  held: TreeAnswer | undefined,
  nodes: readonly TreeAnswerNode[]
): Promise<T | null> {
  const key = newSendKey();
  const shaped = new Set(
    (held?.tuples ?? []).flatMap((tuple) => (tuple.kind === "shaped" ? [tuple.to.id] : []))
  );
  const decisions = nodes.some(
    (node) => Object.hasOwn(DECISIONS_SUPERTAGS, node.supertag) || shaped.has(node.id)
  );
  recordOwnWrite(client, chain.issue, key, decisions);
  return writesOf(client).run(writeOf(chain, label, request, key));
}

/**
 * Gives up Graph's read of `issue` where one is out, as an act's write is about to go: a read of
 * several pages out then can read a page before the write moves or takes a node and another page
 * after it, and so answer with the node on no page, or on two, in place of the read the write's
 * answer is drawn over (`heldRead`) - a new row's node read under its new parent before the move
 * and at the end of the issue's own blocks after it is on none. TanStack's `cancelQueries` ends
 * it at once, its request aborted and the answer held before it put back (`revert`), so the write
 * goes in the same turn, and nothing is done where no read is out. The read given up stays owed,
 * marked stale: the read after a taken delete whose held subtree holds what its answer does not
 * take (`keptUnderDelete`), or after a write that landed with no answer, reads the tree again,
 * and after any other taken act or a refused one the read the settle of the issue's writes makes
 * reads it (`subscribeTreeFreshness`), which reads each marked tree read the page draws.
 */
function giveUpGraphRead(client: QueryClient, issue: string): void {
  const { queryKey } = outlineQuery(issue, "graph");
  if ((client.getQueryState(queryKey)?.fetchStatus ?? "idle") === "idle") return;
  void client.cancelQueries({ exact: true, queryKey });
  void client.invalidateQueries({ exact: true, queryKey, refetchType: "none" });
}

/** Draws `act`, a move whose turn it is, at `body`, the body its turn made on the held read with
 *  the answers before it written in: where the change its press drew names another place, or was
 *  provisional, it is drawn at `body` (`repointPending`), and the row moves once; where its press
 *  drew none - the drawn read greyed it while an act of the node was out - it is drawn from now
 *  until its answer. */
function drawAtTurn(client: QueryClient, chain: Chain, act: MoveAct, body: MoveBody): void {
  const { pending } = act;
  if (pending === undefined) {
    const { entry } = act;
    const change = { body, entry, kind: "place", node: chain.node, provisional: false } as const;
    act.pending = addPending(client, chain.issue, change);
    return;
  }
  const drawn = changesOf(client, chain.issue).pending.find((change) => change.id === pending);
  // Absent and null `after` are two places, so they compare as they are.
  if (
    drawn?.kind === "place" &&
    (drawn.provisional || drawn.body.parent !== body.parent || drawn.body.after !== body.after)
  ) {
    repointPending(client, chain.issue, pending, body);
  }
}

/** The `PATCH` of `body`, a move's or a new row's placing's, under the `placement_seq` `node`
 *  gives (`placed`) - the held read's, or the prose read's for a placing - labelled with `act`'s
 *  entry in the write store, a move drawn at `body` while it is out (`drawAtTurn`), a placing from
 *  its press. A taken answer is kept with the issue's taken moves and the act's pending change
 *  leaves the drawing in one change of the store (`takeAnswer`), so the row stands where the press
 *  drew it, the answer written at the body's place where it names the body's parent, a placing's
 *  node as the prose read gave it where Graph's read does not hold it (this issue's R3); the chain
 *  reads for a move's place where the server's read does not show it (`Chain.place`), and for no
 *  placing's, and goes on. */
function sendMove(
  client: QueryClient,
  chain: Chain,
  act: MoveAct | PlaceAct,
  body: MoveBody,
  node: TreeAnswerNode
): void {
  const request = placed(
    writeRequest("patch", NODE_ROUTE, { id: chain.node, key: chain.issue }, body),
    node
  );
  if (act.kind === "move") drawAtTurn(client, chain, act, body);
  giveUpGraphRead(client, chain.issue);
  const label = CONTROL_LABELS[`edit_${act.entry}`];
  const sent = sendChange(client, chain, label, request, heldRead(client, chain.issue), [node]);
  void sent.then(
    (answer) => {
      chain.acts.shift();
      chain.marks = true;
      if (act.kind === "place") act.done({ answer, status: "taken" });
      else act.done(TAKEN);
      try {
        // A landing with no answer to give says nothing of the place: the change stays drawn at
        // the place its body asked for until the outline read again answers, and the next act
        // goes from the read as it stands, its refusal reading the tree again. `advance` reads
        // whether the server's read shows the place of a move's answer, and the chain reads for it
        // where it does not, but where a page read for it from the press was refused; it reads no
        // page for a new row's placing, whose node no read of the outline is sent for (R3).
        if (answer === null) chain.reads = true;
        const held = act.kind === "place" && act.held !== undefined ? { held: act.held } : {};
        const entry = { answer, body, kind: "place", node: chain.node, ...held } as const;
        const taken = takeAnswer(client, chain.issue, entry, drawnBy([act]));
        const unread = answer === null || act.kind === "place" || act.pageRefused;
        chain.place = unread ? undefined : taken;
      } finally {
        advance(client, chain);
      }
    },
    (error: unknown) => {
      refuse(client, chain, error, act.kind === "move" ? node.placement_seq : undefined);
      advance(client, chain);
    }
  );
}

/** The `DELETE` of `act`'s node, its rows out of the drawing since its confirm's press
 *  (`pressDelete`), under the `placement_seq` and with the count `request` carries. A taken
 *  answer keeps the node cut out of the held read and takes the pending cut out in one change of
 *  the store (`takeCut`), so nothing drawn changes; once the chain is empty, the page reads the
 *  loaded pages once where the held subtree holds what the answer does not take
 *  (`keptUnderDelete`), and marks the other outline reads stale where it does not (`advance`). A
 *  `409 DELETE_COUNT_MOVED` draws the rows again and answers the server's count, which the
 *  confirm opens with again; any other refusal ends as `refuse` ends it. */
function sendDelete(
  client: QueryClient,
  chain: Chain,
  act: DeleteAct,
  request: WriteRequest<NodeDeleted>
): void {
  giveUpGraphRead(client, chain.issue);
  const sending = heldRead(client, chain.issue);
  const subtree = heldSubtree(sending, chain.node) ?? [];
  const sent = sendChange(client, chain, CONTROL_LABELS.edit_delete, request, sending, subtree);
  void sent.then(
    () => {
      chain.acts.shift();
      const held = heldRead(client, chain.issue);
      if (held === undefined || keptUnderDelete(held, chain.node, act.count)) chain.reads = true;
      else chain.marks = true;
      act.done(TAKEN);
      takeCut(client, chain.issue, chain.node, [act.pending]);
      advance(client, chain);
    },
    (error: unknown) => {
      // The count moved: the rows are drawn again and the confirm opens again with the server's
      // count, and nothing more is sent for it until the reader confirms that one. The outline
      // hears of that count here, in the task that draws the rows again, so one commit draws
      // both (this issue's R1); the outcome answers it too, for the line that made the act
      // again (`RowMenu.tsx`).
      if (
        error instanceof ApiError &&
        error.code === DELETE_COUNT_MOVED &&
        error.count !== undefined
      ) {
        chain.acts.shift();
        act.done({ count: error.count, status: "count_moved" });
        dropPending(client, chain.issue, [act.pending]);
        tellCountMoved(client, chain.issue, chain.node, error.count);
      } else {
        refuse(client, chain, error);
      }
      advance(client, chain);
    }
  );
}

/** Puts `act` at the back of its node's chain, clearing the row's line, and runs the chain where
 *  it was empty. */
function press(client: QueryClient, issue: string, node: string, act: Act): void {
  setLine(client, issue, node, undefined);
  const { chains } = stateOf(client);
  const id = hashKey([issue, node]);
  const chain = chains.get(id);
  if (chain !== undefined) {
    chain.acts.push(act);
    return;
  }
  const begun: Chain = { acts: [act], issue, marks: false, node, place: undefined, reads: false };
  chains.set(id, begun);
  advance(client, begun);
}

/** Queues `move` of the node of read id `node` of `issue` on the node's chain, drawn from its
 *  press until its answer (`drawPress`), and reads from the press the next pages its place may
 *  stand on (`readForPending`). Answers how the move ended. A hook's `move` presses it
 *  (`NodeWrites.move`), and so do the new rows, for each move the reader pressed on a new row
 *  before its placing went, once that placing is on the node's chain (`new-rows.ts`). */
export function pressMove(
  client: QueryClient,
  issue: string,
  node: string,
  move: MovePress
): Promise<MoveOutcome> {
  // Drop a press that arrives after a 412 ended the chain but before Graph holds a different
  // placement sequence. Sending it would repeat the stale precondition and cancel the refresh.
  const { refusedMoves } = stateOf(client);
  if (refusedMoves.size > 0) {
    const id = hashKey([issue, node]);
    const refused = refusedMoves.get(id);
    if (refused !== undefined) {
      const seq = heldRead(client, issue)?.nodes?.find((each) => each.id === node)?.placement_seq;
      if (seq == null || seq === refused.seq) {
        refused.dropped += 1;
        writeLine(
          client,
          { issue, node },
          ANSWER_LINES.refused_precondition_failed,
          refused.dropped
        );
        return Promise.resolve(DROPPED);
      }
      refusedMoves.delete(id);
    }
  }
  const { promise, resolve } = Promise.withResolvers<MoveOutcome>();
  const { closed, entry, row, zoomRoot } = move;
  const pending = drawPress(client, issue, node, move);
  const act: MoveAct = {
    closed,
    done: resolve,
    entry,
    kind: "move",
    pageRefused: false,
    pending,
    row,
    zoomRoot,
  };
  press(client, issue, node, act);
  if (pending !== undefined) readForPending(client, issue, node, pending);
  return promise;
}

/** The move of the node of read id `node` of `issue` whose pending change is `id`, while it waits
 *  in its chain or is out. */
function moveOf(client: QueryClient, issue: string, node: string, id: number): MoveAct | undefined {
  return stateOf(client)
    .chains.get(hashKey([issue, node]))
    ?.acts.find((act): act is MoveAct => act.kind === "move" && act.pending === id);
}

/** Draws `move` of the node of read id `node` of `issue` at its press (this issue's R1), from the
 *  read the page draws (`drawnPlanningOf`), the read the menu and the keys judged it on, so a move
 *  pressed before the one before it answers goes from where that one is drawn: a pending change
 *  of the body its entry gives there (`addPending`), provisional where that place may stand past
 *  the loaded pages (`placement.ts`' `provisional`). Answers the change's id; undefined where that
 *  read does not hold the node or greys the entry, and the move is judged at its turn. */
function drawPress(
  client: QueryClient,
  issue: string,
  node: string,
  { closed, entry, row, zoomRoot }: MovePress
): number | undefined {
  const planning = drawnPlanningOf(client, issue, node);
  if (planning === undefined || !(planning.held.nodes ?? []).some((each) => each.id === node)) {
    return undefined;
  }
  const input = { ...planning, closed, node, provisional: true, row, unplaced: false, zoomRoot };
  const verdict = placementOf(input)[entry];
  if (verdict.kind !== "move") return undefined;
  const provisional = verdict.provisional === true;
  return addPending(client, issue, { body: verdict.body, entry, kind: "place", node, provisional });
}

/**
 * Whether the pending change `id` of `issue` is a move whose place the page reads the next pages
 * of Graph's read for (this issue's R1 and R3): while the change is provisional, made from the
 * pages held as if they held every sibling, or the server's read does not show its place
 * (`placeShown`), and that read names a next page. Such a move is drawn after the last row the
 * page draws, and the rows of the pages read for it are drawn before it. A new row's placing
 * reads no page for its place, and a move of a new row's node that the server's read does not
 * hold - the prose read gave it - reads none from its press: no page is read for a new row's node.
 * The outline holds such a move's row in place on the screen meanwhile (`moved-row-anchor.ts`).
 */
export function readsForPlace(client: QueryClient, issue: string, id: number): boolean {
  const changes = changesOf(client, issue);
  const change = changes.pending.find((each) => each.id === id);
  const server = serverRead(client, issue);
  if (
    change?.kind !== "place" ||
    change.entry === "new_below" ||
    change.entry === "new_under" ||
    server === undefined ||
    nextTreeCursor(server) === undefined
  ) {
    return false;
  }
  if (!(server.nodes ?? []).some((each) => each.id === change.node)) return false;
  const at = changes.taken.length + changes.pending.indexOf(change);
  return change.provisional || drawingOf(server, changes).shown[at] !== true;
}

/**
 * Reads the next pages of Graph's read of `issue` from the press of a move of the node of read id
 * `node` until that read shows the place of its pending change `id` (`readsForPlace`). Each page
 * read draws the change again among the rows it brings, makes each provisional change's body again
 * (`replanProvisional`), and reads on; nothing more is read once the change is answered or
 * dropped. The chain's own reads of a page join these (`readNextTreePage`), so each page is read
 * once. A refused page ends these reads and the chain's reads for the move's place once it is
 * taken (`MoveAct.pageRefused`); a move that reads that page first at its turn meets the refusal
 * and draws R8's line.
 */
function readForPending(client: QueryClient, issue: string, node: string, id: number): void {
  if (!readsForPlace(client, issue, id)) return;
  void readNextTreePage(client, issue, "graph").then(
    () => {
      replanProvisional(client, issue);
      readForPending(client, issue, node, id);
    },
    () => {
      const move = moveOf(client, issue, node, id);
      if (move !== undefined) move.pageRefused = true;
    }
  );
}

/**
 * Makes again the body of each provisional pending change of `issue` on the read the page draws
 * with the changes pressed before it (`drawnPlanningOf`'s planning of them), from its act's press
 * - the entry, whether the issue was closed, the row and the zoom root - and draws it there where
 * that is a move now that more pages are read (`repointPending`). One whose entry still reads the
 * next page stays drawn where it is, and one that is grey there is judged at its turn.
 */
function replanProvisional(client: QueryClient, issue: string): void {
  const provisional = changesOf(client, issue).pending.filter(
    (change) => change.kind === "place" && change.provisional
  );
  for (const { id, node } of provisional) {
    const server = serverRead(client, issue);
    const changes = changesOf(client, issue);
    const at = changes.pending.findIndex((change) => change.id === id);
    const act = moveOf(client, issue, node, id);
    if (server === undefined || at < 0 || act === undefined) continue;
    const before = { pending: changes.pending.slice(0, at), taken: changes.taken };
    const planning =
      at === 0 ? planningOf(client, issue, node) : planningOver(server, before, node, false);
    if (planning === undefined || !(planning.held.nodes ?? []).some((each) => each.id === node)) {
      continue;
    }
    const { closed, entry, row, zoomRoot } = act;
    const verdict = placementOf({ ...planning, closed, node, row, unplaced: false, zoomRoot })[
      entry
    ];
    if (verdict.kind === "move") repointPending(client, issue, id, verdict.body);
  }
}

/** Queues the delete of the node of read id `node` of `issue`, confirmed for `count` nodes, on the
 *  node's chain, and draws it from the confirm's press until its answer (this issue's R1): a
 *  pending change cuts the node's rows and its held subtree's out of the read the page draws,
 *  each node Dispatch keeps aside (`cutForDelete`). Answers how the delete ended. */
function pressDelete(
  client: QueryClient,
  issue: string,
  node: string,
  count: number
): Promise<DeleteOutcome> {
  const { promise, resolve } = Promise.withResolvers<DeleteOutcome>();
  const pending = addPending(client, issue, { kind: "cut", node });
  press(client, issue, node, { count, done: resolve, kind: "delete", pending });
  return promise;
}

/**
 * Places the node of read id `node`, a new row's (R3), with the one `PATCH` of `body` - the place
 * `placement.ts` gave the row as `entry` made it - under the `placement_seq` of `held`, the node
 * as the read of the issue's prose blocks gave it with a rank (this issue's R3), or, with none
 * given, as Graph's held read holds the node at its turn, on the node's own chain, as a move goes
 * (`PlaceOutcome`). It is drawn at the place of `body` from now until its answer, `held` put there
 * where Graph's read does not hold the node, so a move pressed on the row before the answer goes
 * from there; a taken answer is kept with the issue's taken moves and drawn over the server's read
 * as a move's is (`heldRead`), and answered; a refusal draws the node where the server keeps it,
 * with the row's line (R8, `refuse`). Once the chain is empty after a taken placing the outline
 * reads are marked stale, and none is read (`advance`).
 */
export function placeNode(
  client: QueryClient,
  issue: string,
  node: string,
  body: MoveBody,
  entry: NewEntry,
  held?: TreeAnswerNode
): Promise<PlaceOutcome> {
  const { promise, resolve } = Promise.withResolvers<PlaceOutcome>();
  const drawn = { body, entry, kind: "place", node, provisional: false } as const;
  const pending = addPending(client, issue, held === undefined ? drawn : { ...drawn, held });
  press(client, issue, node, { body, done: resolve, entry, held, kind: "place", pending });
  return promise;
}

/** Whether an act of the node of read id `node` of `issue` is out or waiting in its chain
 *  (`NodeWrites.busy`). */
export function nodeBusy(client: QueryClient, issue: string, node: string): boolean {
  return stateOf(client).chains.has(hashKey([issue, node]));
}

/** How a hook hears each change of the lines of `state`'s rows (`setLine`). */
function useLineListener(state: NodeWriteState): (listener: () => void) => () => void {
  return useCallback(
    (listener: () => void) => {
      state.listeners.add(listener);
      return () => {
        state.listeners.delete(listener);
      };
    },
    [state]
  );
}

/** The acts of Graph's node menu for one issue (`NodeWrites` without its `lines`), for a caller
 *  that draws no line: it is drawn again for no line that changes (`useNodeActs`). */
export type NodeActs = Omit<NodeWrites, "lines">;

/**
 * The acts of Graph's node menu for `issue` (`NodeActs`), under the page's query client, as
 * `useNodeWrites` has them, with no line: the editor's move keys and the delete's confirm, which
 * draw none, queue on the node's one chain and write its rows' lines all the same, and are drawn
 * again for no line that changes.
 */
export function useNodeActs({ closed, key, zoomRoot }: NodeWritesIssue): NodeActs {
  const queryClient = useQueryClient();
  const move = useCallback(
    (node: string, entry: MoveEntry, row?: PlacementRow) =>
      pressMove(queryClient, key, node, { closed, entry, row, zoomRoot }),
    [closed, key, queryClient, zoomRoot]
  );
  const remove = useCallback(
    (node: string, expectedCount: number) => pressDelete(queryClient, key, node, expectedCount),
    [key, queryClient]
  );
  const count = useCallback(
    async (node: string, signal?: AbortSignal): Promise<DeleteCount> => {
      try {
        const { count: taken } = await dryRunDelete(key, node, signal);
        return { count: taken, status: "counted" };
      } catch (error) {
        if (signal?.aborted === true) throw error;
        const held = heldRead(queryClient, key);
        const line = refusalLine(error, held === undefined ? undefined : { held, node });
        if (line.retry) return FAILED;
        if (line.reads) readOutlinesAgain(queryClient, key);
        return { line, status: "refused" };
      }
    },
    [key, queryClient]
  );
  const grey = useCallback(
    (node: string, reason: GreyReason) =>
      setLine(queryClient, key, node, { text: ANSWER_LINES[reason] }),
    [key, queryClient]
  );
  const busy = useCallback((node: string) => nodeBusy(queryClient, key, node), [key, queryClient]);
  return useMemo(() => ({ busy, count, grey, move, remove }), [busy, count, grey, move, remove]);
}

/**
 * The writes of Graph's node menu for `issue` (`NodeWrites`), under the page's query client,
 * whose held tree is Graph's outline read. Every hook of one client shares each node's chain and
 * each row's line, so the menu and the editor's keys queue on one chain, and a line outlives the
 * menu that drew it. A move takes whether the issue is closed and its zoom root as they stood at
 * its press; each act reads the held read as it stands at its turn, never one a render held.
 */
export function useNodeWrites(issue: NodeWritesIssue): NodeWrites {
  const state = stateOf(useQueryClient());
  const subscribe = useLineListener(state);
  const lines = useSyncExternalStore(subscribe, () => state.lines.get(issue.key) ?? NO_LINES);
  const acts = useNodeActs(issue);
  return useMemo(() => ({ ...acts, lines }), [acts, lines]);
}

/** The line of the row of read id `node` of `issue` (`NodeWrites.lines`), or undefined where it
 *  has none or `node` is undefined: the row that draws it is drawn again for its own line alone. */
export function useNodeWriteLine(issue: string, node: string | undefined): NodeLine | undefined {
  const state = stateOf(useQueryClient());
  const subscribe = useLineListener(state);
  return useSyncExternalStore(subscribe, () =>
    node === undefined ? undefined : state.lines.get(issue)?.get(node)
  );
}

/** The last delete of `issue` the server refused with the count it takes now (`MovedCount`),
 *  undefined while none was and where `issue` is undefined - an outline that is not Graph's. The
 *  caller is drawn again as each such refusal is told, in the change that draws the rows it
 *  refused again (`sendDelete`). */
export function useDeleteCountMoved(issue: string | undefined): MovedCount | undefined {
  const state = stateOf(useQueryClient());
  const subscribe = useLineListener(state);
  return useSyncExternalStore(subscribe, () =>
    issue === undefined ? undefined : state.moved.get(issue)
  );
}

/**
 * `answer`, an outline read of `issue` the page draws, with the moves the server took alone drawn
 * over it: where it is the read Graph's cache entry holds (`serverRead`), Graph's held read
 * (`heldRead`), the same read while neither changes; any other read - Conversation's - as the
 * server answered it. What reads a node where the server holds it reads this, and no change
 * pressed and not answered yet (`useDrawnTree`). The caller is drawn again at each change of the
 * issue's taken moves, as at each answer of the query it reads `answer` from.
 */
export function useTakenTree(
  issue: string,
  answer: TreeAnswer | undefined
): TreeAnswer | undefined {
  const client = useQueryClient();
  const subscribe = useCallback(
    (listener: () => void) => subscribeIssueChanges(client, issue, listener),
    [client, issue]
  );
  const taken = useSyncExternalStore(subscribe, () => changesOf(client, issue).taken);
  if (answer === undefined || answer !== serverRead(client, issue)) return answer;
  return projected(answer, taken);
}

/**
 * `answer`, an outline read of `issue` the page draws, as Graph draws it (this issue's R1): where
 * it is the read Graph's cache entry holds (`serverRead`), Graph's held read with each change
 * pressed and not answered yet drawn over it (`drawnRead`), the held read itself where none is
 * pending, and the same read while nothing changes; any other read - Conversation's - as the
 * server answered it. The caller is drawn again at each change of the issue's changes
 * (`pending-changes.ts`' `useIssueChanges`), as at each answer of the query it reads `answer`
 * from, so a press draws its change in the render it asks for, and an answer that settles it
 * draws no second place.
 */
export function useDrawnTree(
  issue: string,
  answer: TreeAnswer | undefined
): TreeAnswer | undefined {
  const client = useQueryClient();
  const changes = useIssueChanges(issue);
  if (answer === undefined || answer !== serverRead(client, issue)) return answer;
  return drawnOver(answer, changes);
}

/** Nothing to stop hearing: the subscription of a hook that asks about no node. */
const HEARS_NOTHING = (): void => undefined;

/**
 * Whether the page's own delete took the node of read id `node` out of the read Graph draws of
 * `issue` (this issue's R1 and R3): the node of a delete pressed and not answered yet, or of one
 * the server took or refused as gone that no read since holds (`PendingCut`, `TakenCut`), or a
 * node of its subtree on Graph's read as the cache holds it that the drawn read leaves out - each
 * but those Dispatch keeps (`cutForDelete`). No page past the loaded ones holds such a node for
 * the page, so an address that names one reads none for it (`slots/body.tsx`). False where `node`
 * is undefined, which hears no change. The caller is drawn again at a change of the issue's
 * changes that changes the answer, and at no other.
 */
export function useCutByPage(issue: string, node: string | undefined): boolean {
  const client = useQueryClient();
  const subscribe = useCallback(
    (listener: () => void) =>
      node === undefined ? HEARS_NOTHING : subscribeIssueChanges(client, issue, listener),
    [client, issue, node]
  );
  return useSyncExternalStore(subscribe, () => {
    if (node === undefined) return false;
    const changes = changesOf(client, issue);
    const cuts = [...changes.taken, ...changes.pending].flatMap((change) =>
      change.kind === "cut" ? [change.node] : []
    );
    if (cuts.includes(node)) return true;
    const server = serverRead(client, issue);
    if (cuts.length === 0 || server === undefined) return false;
    if ((drawnRead(client, issue)?.nodes ?? []).some((each) => each.id === node)) return false;
    return cuts.some((cut) => heldSubtree(server, cut)?.some((each) => each.id === node) === true);
  });
}
