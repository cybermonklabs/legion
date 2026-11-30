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
import { type Query, routeUrl } from "../../../api/paths";
import { refreshQueries } from "../../../api/query-refresh";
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
} from "../tree-read/tree-read";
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
 * re-read of the outline after them. The menu (`RowMenu.tsx`) and the editor's keys call these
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
 * the order taken (`NodeWriteState.taken`), until a read of the outline that began after it was
 * taken answers (`trustServerReads`), and the page draws the server's read with each of them
 * written over it (`heldRead`, `useTakenTree`): the answer's `parent`, `after` and
 * `placement_seq`, and nothing else, so every other field of the node stays as the read answered
 * it. Where the read holds no node the answer's `after` names - a gone sibling, which no
 * read holds, or one past the loaded pages - the node is written at the place its body asked for:
 * first in its band where the body's `after` was null, last in its band otherwise, since the
 * server answers a named `after` with that same sibling. An answer's `after` that names the
 * issue's memo puts the node where the memo stands among the ranked children, after the issue's
 * conversation, and the memo goes where the walk then stands it: right after the node where the
 * place stands before it by rank and the server's read shows that place, first among the issue's
 * children otherwise (`placement.ts`' `siblingPlace`). Whether the server's read shows a place is
 * read on that read, with the child an answer's `after` names looked up where the earlier entries
 * put it, and with no node whose latest taken move it does not show as evidence (`readingOf`).
 * Each read of the server is drawn over anew, every taken move in order, so each is placed among
 * the children that read holds, a page read since among them.
 *
 * The acts of one node wait in one chain, in press order, whichever hook pressed them. A move's
 * body is made by `placement.ts` as the move's turn comes, on the read the page draws
 * (`heldRead`), with the nodes whose children may go on past the loaded pages as the server's
 * walk stands them (`openOf`), as the menu's verdicts are (`row-edits.tsx`' `verdictsFor`). A
 * move of a node whose latest taken move stands right after a sibling past the loaded pages, or
 * one that names or passes a sibling drawn at a place the server's read does not show, reads the
 * next page first (R4, `planningOf`), in the menu and in the chain, and draws R8's line where that
 * page is refused. A move whose entry is grey by then is dropped with its reason, and so is each
 * move after it; a refusal of an act drops each move after it too, and the row's line says why
 * and how many moves were not sent. A delete waits its turn the same way and goes with the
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
 * (`subscribeTreeFreshness`). The editor's move keys check `NodeWrites.busy` so a key pressed
 * while an act is out waits its turn, rather than being judged on the read that act's answer is
 * about to change.
 *
 * A new row's node (R3) is placed the same way, on its own chain (`placeNode`): one `PATCH` of
 * the place its entry gave it, under the `placement_seq` the read that first held it ranked
 * answered, its answer kept as a move's is and handed to `new-rows.ts`, which lets the new row go
 * once the held read holds the node where the `PATCH` put it (`placement.ts`' `standsAt`): ranked
 * under the parent the answer names, or, where no answer came, under the body's parent at the
 * place the body asked for.
 *
 * Once a node's chain is empty after a taken act, or after a refusal that says the page read a
 * stale tree or a node that is gone (412, `409 NODE_GONE`, 404), the page reads each outline read
 * it holds again, once, its loaded pages included (`readOutlinesAgain`). This includes any pages
 * read to find the moved node's place. After any other refusal it reads nothing. A retype, a
 * write of the room that sends no request, has them read again once it is taken, or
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
  /** Queues `entry` for the node of read id `node`, from `row` as `placementOf` takes it, and
   *  answers once it is taken, refused or dropped. */
  readonly move: (node: string, entry: MoveEntry, row?: PlacementRow) => Promise<MoveOutcome>;
  /** The delete's dry run of the node (`dryRunDelete`). Once `signal` aborts it rejects with the
   *  signal's reason, and its answer is dropped. A refusal that says the node is gone reads the
   *  outline reads again. */
  readonly count: (node: string, signal?: AbortSignal) => Promise<DeleteCount>;
  /** The confirmed delete of the node: sent once each act queued before it has ended, with the
   *  newest `placement_seq` and `expectedCount` as confirmed. It is never sent again by itself. */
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
   *  then is judged at its turn (`move`), never on that read. */
  readonly busy: (node: string) => boolean;
}

/** What a move carries from its press to its turn. */
interface MovePress {
  readonly closed: boolean;
  readonly entry: MoveEntry;
  readonly row: PlacementRow | undefined;
  readonly zoomRoot: string | undefined;
}

interface MoveAct extends MovePress {
  readonly kind: "move";
  readonly done: (outcome: MoveOutcome) => void;
}

interface DeleteAct {
  readonly kind: "delete";
  readonly count: number;
  readonly done: (outcome: DeleteOutcome) => void;
}

/** The one `PATCH` that places a new row's node where R3 puts it (`new-rows.ts`), from the entry
 *  that made the row: its body is the place `placement.ts` gave the row as it was made, and it
 *  goes under the node's `placement_seq` as the held read holds it at its turn. */
interface PlaceAct {
  readonly kind: "place";
  readonly body: MoveBody;
  readonly entry: NewEntry;
  readonly done: (outcome: PlaceOutcome) => void;
}

type Act = MoveAct | DeleteAct | PlaceAct;

/** The acts of one node of one issue, in press order, the first of them the one whose turn it
 *  is. */
interface Chain {
  readonly issue: string;
  readonly node: string;
  readonly acts: Act[];
  /** The last move or placing of the chain the server took (`TakenEntry`), until `advance` reads
   *  whether Graph's read as the cache holds it shows its place (`shownOn`). The chain reads for
   *  that place before planning its next act or refreshing the outlines; `advance` clears it
   *  where that read shows the place, where it names no next page, or where no read is held, and
   *  `readToPlace` clears it where a page is refused. */
  place: TakenEntry | undefined;
  /** Whether an act of the chain was taken, or refused with an answer that says the tree is
   *  stale: what reads the outline reads again once the chain is empty. */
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

/** A move or a new row's placing the server took: the read id of its node (`node`), the server's
 *  answer and the body that asked for it (`TakenPlace`), and the number `NodeWriteState.seq` gave
 *  it as it was taken (`at`). */
interface TakenEntry extends TakenPlace {
  readonly answer: NodeMoved;
  readonly at: number;
  readonly node: string;
}

/** The chains and the lines of one client, as `tree-read.ts` keeps the pages out: one for the
 *  app, whichever hook pressed an act; and the moves and placings the server took that the read
 *  of Graph's outline the cache holds may not hold yet. */
interface NodeWriteState {
  readonly chains: Map<string, Chain>;
  readonly lines: Map<string, ReadonlyMap<string, NodeLine>>;
  /** The hooks that hear each change of `lines` (`setLine`). */
  readonly listeners: Set<() => void>;
  /** By issue, each move and placing the server took since the read of Graph's outline the cache
   *  holds began, in the order taken (`take`). Each list is replaced, never changed, so a hook
   *  holds one list for one state. A read that began after an entry was taken drops it once it
   *  answers (`trustServerReads`). */
  readonly taken: Map<string, readonly TakenEntry[]>;
  /** The hooks and the new rows' watches that hear each change of `taken`, each told the issue
   *  whose list changed (`subscribeTaken`). */
  readonly takenListeners: Set<(issue: string) => void>;
  /** By issue, the number `seq` gave the last read of Graph's outline as it began. */
  readonly started: Map<string, number>;
  /** The last number given to an entry of `taken` or to a read's start, one more each time. */
  seq: number;
}

const states = new WeakMap<QueryClient, NodeWriteState>();

const NO_LINES: ReadonlyMap<string, NodeLine> = new Map();
const NO_TAKEN: readonly TakenEntry[] = [];
const TAKEN = { status: "taken" } as const;
const DROPPED = { status: "dropped" } as const;
const FAILED = { status: "failed" } as const;
const READ_NEXT: Next = { kind: "read_next" };
const GONE: Next = { kind: "drop", reason: undefined };

/** `client`'s state, made on its first use, which then hears each read of Graph's outline in the
 *  cache (`trustServerReads`). */
function stateOf(client: QueryClient): NodeWriteState {
  let state = states.get(client);
  if (state === undefined) {
    state = {
      chains: new Map(),
      lines: new Map(),
      listeners: new Set(),
      seq: 0,
      started: new Map(),
      taken: new Map(),
      takenListeners: new Set(),
    };
    states.set(client, state);
    trustServerReads(client, state);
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

/** The moves and placings of `issue` the server took that `state` keeps (`NodeWriteState.taken`),
 *  one list while none is taken or dropped. */
function takenOf(state: NodeWriteState, issue: string): readonly TakenEntry[] {
  return state.taken.get(issue) ?? NO_TAKEN;
}

/** Graph's held outline read of `issue` as the page draws it and plans each act on it: the
 *  server's (`serverRead`) with each move and placing the server took since that read began
 *  written over it (`projected`). */
export function heldRead(client: QueryClient, issue: string): TreeAnswer | undefined {
  const server = serverRead(client, issue);
  return server === undefined ? undefined : projected(server, takenOf(stateOf(client), issue));
}

/** What a verdict of a node of an issue is planned on, the chain's and the menu's alike
 *  (`placement.ts`' `PlacementInput`): the read the page draws (`held`), the nodes whose children
 *  may go on past the loaded pages as the server's walk stands them (`open`), whether a taken
 *  move left the node right after a sibling past those pages (`placeUnread`), and the nodes whose
 *  latest taken move the server's read does not show while it names a next page (`unshown`). */
export type Planning = Pick<PlacementInput, "held" | "open" | "placeUnread" | "unshown">;

/** The planning of the node of read id `node` of `issue` (`Planning`), from Graph's read as
 *  `client`'s cache holds it, read once, and the issue's taken moves and placings; undefined where
 *  no read is held. `nextOf` and `row-edits.tsx`' `verdictsFor` both plan on it. */
export function planningOf(client: QueryClient, issue: string, node: string): Planning | undefined {
  const server = serverRead(client, issue);
  if (server === undefined) return undefined;
  const taken = takenOf(stateOf(client), issue);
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

/**
 * Reads each outline read of `issue` the cache holds again, once, its loaded pages and older
 * comment pages included (`readTree`), and marks it stale: each of `outlines`, both by default. A
 * read a write of the issue holds (`subscribeTreeFreshness`, which leaves it no enabled observer)
 * is only marked: the hold owes it, and reads it once the last write settles. The scheduler reads
 * an observed outline after any older request settles, so that request's answer cannot pay for
 * the refresh. A new row's wait reads Graph's alone (`new-rows.ts`).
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
 *  before no child `nodes` holds, it is right after the parent's own subtree, the place past the
 *  loaded pages, which ends with the subtree of its last child that `nodes` holds, and is the
 *  parent alone where it holds none. */
function placeIn(nodes: readonly TreeAnswerNode[], from: number, place: SiblingPlace): number {
  if (place.kind === "after") return subtreeEnd(nodes, nodes.indexOf(place.child));
  return place.child === undefined ? subtreeEnd(nodes, from) : nodes.indexOf(place.child);
}

/** Has `client`'s cache tell `state` of each read of Graph's outline of an issue. A read that
 *  begins (a `fetch`) takes the next number (`NodeWriteState.started`). Once one answers - a
 *  `success` that no `setQueryData` wrote (`manual`) - or the cache no longer holds that outline,
 *  each taken move or placing of the issue numbered before the last read began is dropped
 *  (`dropTaken`): that read holds the node where the server's walk stands it. A move answered
 *  while the read was out stays until a read that began after it answers. A next page's merge
 *  and an older comment page are written by `setQueryData`, and drop none. */
function trustServerReads(client: QueryClient, state: NodeWriteState): void {
  client.getQueryCache().subscribe((event) => {
    const begins = event.type === "updated" && event.action.type === "fetch";
    const answers =
      event.type === "removed" ||
      (event.type === "updated" && event.action.type === "success" && !event.action.manual);
    if (!begins && !answers) return;
    const [, issue] = event.query.queryKey;
    if (typeof issue !== "string") return;
    if (event.query.queryHash !== hashKey(outlineQuery(issue, "graph").queryKey)) return;
    if (begins) {
      state.seq += 1;
      state.started.set(issue, state.seq);
    } else {
      dropTaken(state, issue, state.started.get(issue) ?? 0);
    }
  });
}

/** Tells each listener of `state`'s taken moves that `issue`'s list changed. */
function tellTaken(state: NodeWriteState, issue: string): void {
  for (const listener of [...state.takenListeners]) listener(issue);
}

/** Drops each move and placing of `issue` that `state` keeps numbered before `started`, the number
 *  a read of Graph's outline took as it began, and tells each listener where it drops any. */
function dropTaken(state: NodeWriteState, issue: string, started: number): void {
  const now = takenOf(state, issue);
  const kept = now.filter((entry) => entry.at > started);
  if (kept.length === now.length) return;
  if (kept.length === 0) state.taken.delete(issue);
  else state.taken.set(issue, kept);
  tellTaken(state, issue);
}

/** Keeps `taken`, the move or placing of the node of read id `node` the server took (its answer,
 *  and the body it answered), last among `issue`'s, numbered next (`TakenEntry`), tells each
 *  listener, and answers the entry. */
function take(
  client: QueryClient,
  issue: string,
  node: string,
  taken: Omit<TakenEntry, "at" | "node">
): TakenEntry {
  const state = stateOf(client);
  state.seq += 1;
  const entry: TakenEntry = { ...taken, at: state.seq, node };
  state.taken.set(issue, [...takenOf(state, issue), entry]);
  tellTaken(state, issue);
  return entry;
}

/** The read ids `withoutStaleCopies` reads `server` without the earlier copy of: the node of each
 *  of `taken`, and the issue's memo `server` holds beside it (`placement.ts`' `memoIn`), which a
 *  page read after the node moved before it or past it holds again where the walk stands it. */
function movedIds(server: TreeAnswer, taken: readonly TakenEntry[]): ReadonlySet<string> {
  const ids = new Set<string>();
  for (const { node } of taken) {
    if (ids.has(node)) continue;
    ids.add(node);
    const memo = memoIn(server, node);
    if (memo !== undefined) ids.add(memo.id);
  }
  return ids;
}

/**
 * `server`, Graph's read as the cache holds it, without the earlier copy of each node of `ids`
 * that it holds twice: the subtree of the node's first place (`cutSubtree`), where a page read
 * after a taken move holds the node again, where the server's walk stands it then. The ids held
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
 *  of `entry`: it holds the node and the parent the answer names, and shows the place among that
 *  parent's children (`placement.ts`' `siblingPlace`), with no node of `unshown` as the child the
 *  place stands after or as the memo, and the child the answer names looked up on `drawn`, `fresh`
 *  with the earlier entries written over it. */
function placeShown(
  fresh: TreeAnswer,
  drawn: TreeAnswer,
  entry: TakenEntry,
  unshown: ReadonlySet<string>
): boolean {
  const nodes = fresh.nodes ?? [];
  const own = nodes.find((each) => each.id === entry.node);
  const under = nodes.find((each) => names(each, entry.answer.parent));
  if (own === undefined || under === undefined) return false;
  return siblingPlace(fresh, under.id, own, entry, unshown, drawn).shown;
}

/**
 * What the page reads of `taken`, an issue's taken moves and placings, on one read of the server
 * (`readingOf`), without the stale copies of their nodes (`withoutStaleCopies`): by each entry's
 * index, whether that read shows its place (`shown`, `placeShown`), with no node whose latest
 * entry before it the read does not show as evidence; that read with each entry written over it
 * in order (`read`, `movedIn`), the read the page draws and plans on; and the nodes whose latest
 * entry the read does not show (`unshown`).
 */
interface Reading {
  readonly read: TreeAnswer;
  readonly shown: readonly boolean[];
  readonly taken: readonly TakenEntry[];
  readonly unshown: ReadonlySet<string>;
}

/** The last reading made of each read of the server (`readingOf`). */
const readings = new WeakMap<TreeAnswer, Reading>();

/** The reading of `taken` on `server` (`Reading`): the same one for the same server read and the
 *  same list of entries. A node is no evidence of a later entry's place only while the server's
 *  read does not show its own latest entry (`unshown`). The child an entry's answer names as
 *  `after` is looked up on the read with the earlier entries written over it, where a shown entry
 *  may have put it under another parent; whether the parent's children may go on, and each proof
 *  of a place before a child, are read on the server's read (`placeShown`). `read` is the server's
 *  read without stale copies itself where no entry changed a node. */
function readingOf(server: TreeAnswer, taken: readonly TakenEntry[]): Reading {
  const kept = readings.get(server);
  if (kept?.taken === taken) return kept;
  const fresh = withoutStaleCopies(server, movedIds(server, taken));
  const start = fresh.nodes ?? [];
  let nodes = start;
  const unshown = new Set<string>();
  const shown = taken.map((entry) => {
    const drawn = nodes === start ? fresh : { ...fresh, nodes };
    const flag = placeShown(fresh, drawn, entry, unshown);
    nodes = movedIn(drawn, entry, flag);
    if (flag) unshown.delete(entry.node);
    else unshown.add(entry.node);
    return flag;
  });
  const read = nodes === start ? fresh : { ...fresh, nodes };
  const reading = { read, shown, taken, unshown };
  readings.set(server, reading);
  return reading;
}

/** Whether `server`, Graph's read as the cache holds it, shows the place of `entry`: its flag in
 *  the reading of `taken`, the issue's taken moves and placings (`readingOf`). Where `taken` no
 *  longer holds `entry`, a read of the server that began after it was taken has answered
 *  (`trustServerReads`): that read stands the node where the server's walk stands it, but it reads
 *  only as many pages as were loaded before it (`readTree`), so it shows the place where it holds
 *  the node, and where it holds the node on no page the chain reads on for its place. */
function shownOn(server: TreeAnswer, entry: TakenEntry, taken: readonly TakenEntry[]): boolean {
  const at = taken.indexOf(entry);
  if (at < 0) return (server.nodes ?? []).some((each) => each.id === entry.node);
  return readingOf(server, taken).shown[at] === true;
}

/**
 * `read`'s nodes with `entry`, a taken move or placing of its node, written over them: the node's
 * whole subtree, on every page it stands on (`cutSubtree`), under the answer's `parent`, among all
 * of that parent's children the pages hold, after the answer's `after`, or at the place the body
 * asked for where the pages hold no child that `after` names (`placeIn`), in the walk's order, so
 * each later entry reads it there, and the node's `placement_seq` the answer's. The place is read
 * on `read` as it stands, the node set aside where it stands there (`placement.ts`'
 * `siblingPlace`). The issue's memo, where that parent holds one (`SiblingPlace`'s `memo`), goes
 * where the walk then stands it: right after the node's subtree where the place stands before it
 * by rank and `shown` says the server's read shows the place, and first among the issue's
 * children otherwise. Where `read` holds no such node its nodes are answered as they are; where it
 * holds no such parent, the node keeps its place and takes the answer's `placement_seq` alone.
 */
function movedIn(read: TreeAnswer, entry: TakenEntry, shown: boolean): TreeAnswerNode[] {
  const { answer } = entry;
  const nodes = read.nodes ?? [];
  const at = nodes.findIndex((each) => each.id === entry.node);
  const own = nodes[at];
  if (own === undefined) return nodes;
  const renewed = { ...own, placement_seq: answer.placement_seq };
  const { rest, subtree } = cutSubtree(nodes, at);
  const from = rest.findIndex((each) => names(each, answer.parent));
  const parent = rest[from];
  if (parent === undefined) return [...nodes.slice(0, at), renewed, ...nodes.slice(at + 1)];
  const ref = own.parent?.id === parent.id ? own.parent : parentRef(rest, parent);
  const place = siblingPlace(read, parent.id, own, entry);
  const to = placeIn(rest, from, place);
  const top = { ...renewed, parent: ref };
  const moved = [...rest.slice(0, to), top, ...subtree.slice(1), ...rest.slice(to)];
  const { memo } = place;
  if (memo === undefined) return moved;
  const cut = cutSubtree(moved, moved.indexOf(memo.node));
  const end =
    memo.first || !shown
      ? cut.rest.indexOf(parent) + 1
      : subtreeEnd(cut.rest, cut.rest.indexOf(top));
  return [...cut.rest.slice(0, end), ...cut.subtree, ...cut.rest.slice(end)];
}

/** `server`, Graph's read as the cache holds it, with `taken`, the moves and placings the server
 *  took since that read began, written over it at the place each answer names, or the one its
 *  body asked for (`Reading.read`): the read the page draws and plans on, the same read for the
 *  same server read and the same list of entries, and `server` itself where `taken` holds none. */
function projected(server: TreeAnswer, taken: readonly TakenEntry[]): TreeAnswer {
  return taken.length === 0 ? server : readingOf(server, taken).read;
}

/** Whether, in `reading`, the reading of an issue's taken moves and placings on a read of the
 *  server that names a next page, the latest entry that moved the node of read id `node` stands at
 *  a place that read does not show, right after a sibling that no node of the read the page draws
 *  names - one past the loaded pages (`PlacementInput.placeUnread`): the node is drawn at the place
 *  its body asked for, which says nothing of its siblings past those pages, so a move that names a
 *  sibling reads the next page first (R4). */
function unreadPlace({ read, shown, taken }: Reading, node: string): boolean {
  for (let at = taken.length - 1; at >= 0; at -= 1) {
    const entry = taken[at];
    if (entry?.node !== node) continue;
    const { after } = entry.answer;
    if (after === null || shown[at] === true) return false;
    return !(read.nodes ?? []).some((each) => names(each, after));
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
  for (const listener of [...state.listeners]) listener();
}

/** Writes the row's line: `lead`, then how many moves were dropped, where any were. */
function writeLine(
  client: QueryClient,
  chain: Chain,
  lead: string | undefined,
  dropped: number,
  extra: Omit<NodeLine, "text"> = {}
): void {
  const count =
    dropped === 0
      ? undefined
      : `${dropped} ${dropped === 1 ? ANSWER_LINES.dropped_move : ANSWER_LINES.dropped_moves}`;
  const text = [lead, count].filter((part) => part !== undefined).join(" ");
  if (text !== "") setLine(client, chain.issue, chain.node, { ...extra, text });
}

/** Takes every move queued in `chain` out of it; its deletes stay. */
function takeMoves(chain: Chain): MoveAct[] {
  const moves = chain.acts.filter((act): act is MoveAct => act.kind === "move");
  const rest = chain.acts.filter((act) => act.kind !== "move");
  chain.acts.splice(0, chain.acts.length, ...rest);
  return moves;
}

/** The act whose turn it is was refused, sent or not: it ends with `error`'s line, every move
 *  after it is dropped, and the row says why and how many. */
function refuse(client: QueryClient, chain: Chain, error: unknown): void {
  const act = chain.acts.shift();
  if (act === undefined) return;
  const held = heldRead(client, chain.issue);
  const line = refusalLine(error, held === undefined ? undefined : { held, node: chain.node });
  const dropped = takeMoves(chain);
  act.done({ line, status: "refused" });
  for (const move of dropped) move.done(DROPPED);
  if (line.reads) chain.reads = true;
  const again = {
    act:
      act.kind === "move"
        ? () => pressMove(client, chain.issue, chain.node, act)
        : act.kind === "place"
          ? () => placeNode(client, chain.issue, chain.node, act.body, act.entry)
          : () => pressDelete(client, chain.issue, chain.node, act.count),
    moves: act.kind !== "delete",
  };
  writeLine(client, chain, line.text, dropped.length, {
    ...(line.container === undefined ? {} : { container: line.container }),
    ...(line.retry ? { again } : {}),
  });
}

/** The act whose turn it is goes unsent: its entry is grey for `reason`, or the held read no
 *  longer holds its node (no reason). It and every move after it are dropped; a new row's
 *  placing (`PlaceAct`) answers as a move does. */
function drop(client: QueryClient, chain: Chain, reason: GreyReason | undefined): void {
  const act = chain.acts.shift();
  if (act === undefined) return;
  const dropped = [...(act.kind === "delete" ? [] : [act]), ...takeMoves(chain)];
  if (act.kind === "delete") act.done(DROPPED);
  const outcome: Extract<MoveOutcome, { readonly status: "dropped" }> =
    reason === undefined ? DROPPED : { reason, status: "dropped" };
  for (const move of dropped) move.done(outcome);
  const lead = reason === undefined ? undefined : ANSWER_LINES[reason];
  writeLine(client, chain, lead, dropped.length);
}

/** What the act whose turn it is does, from the node's planning now (`planningOf`), as the menu's
 *  verdicts are made (`row-edits.tsx`' `verdictsFor`). */
function nextOf(client: QueryClient, chain: Chain, act: Act): Next {
  const planning = planningOf(client, chain.issue, chain.node);
  if (planning === undefined) return GONE;
  const { held } = planning;
  const node = held.nodes?.find((each) => each.id === chain.node);
  if (node === undefined) return nextTreeCursor(held) === undefined ? GONE : READ_NEXT;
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
 * empty, removes it and refreshes the outlines if an act requested a refresh.
 */
function advance(client: QueryClient, chain: Chain): void {
  if (chain.place !== undefined) {
    const server = serverRead(client, chain.issue);
    const taken = takenOf(stateOf(client), chain.issue);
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
 *  refusal drawn on the row (`inline`), holding the issue's tree reads while it is out. */
function writeOf<T>(chain: Chain, label: string, request: WriteRequest<T>) {
  return {
    detail: null,
    inline: true,
    issue: chain.issue,
    kind: plainWrite,
    label,
    presentation: "indicator",
    request,
    target: `node:${chain.issue}:${chain.node}`,
  } as const;
}

/**
 * Gives up Graph's read of `issue` where one is out, as an act's write is about to go: a read of
 * several pages out then can read a page before the write moves or takes a node and another page
 * after it, and so answer with the node on no page, or on two, in place of the read the write's
 * answer is drawn over (`heldRead`) - a new row's node read under its new parent before the move
 * and at the end of the issue's own blocks after it is on none. TanStack's `cancelQueries` ends
 * it at once, its request aborted and the answer held before it put back (`revert`), so the write
 * goes in the same turn, and nothing is done where no read is out. The read given up stays owed,
 * marked stale: the read after a taken answer (R7) reads the tree again, and so does the read the
 * settle of the issue's writes makes after a refused one (`subscribeTreeFreshness`).
 */
function giveUpGraphRead(client: QueryClient, issue: string): void {
  const { queryKey } = outlineQuery(issue, "graph");
  if ((client.getQueryState(queryKey)?.fetchStatus ?? "idle") === "idle") return;
  void client.cancelQueries({ exact: true, queryKey });
  void client.invalidateQueries({ exact: true, queryKey, refetchType: "none" });
}

/** The `PATCH` of `body`, a move's or a new row's placing's, under the `placement_seq` the held
 *  read gives `node` (`placed`), labelled with `act`'s entry in the write store: a taken answer is
 *  kept with the issue's taken moves (`take`), which the page draws and plans over the server's
 *  read; the chain reads for its place where that read does not show it (`Chain.place`), and goes
 *  on. */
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
  giveUpGraphRead(client, chain.issue);
  const sent = writesOf(client).run(writeOf(chain, CONTROL_LABELS[`edit_${act.entry}`], request));
  void sent.then(
    (answer) => {
      chain.acts.shift();
      chain.reads = true;
      if (act.kind === "place") act.done({ answer, status: "taken" });
      else act.done(TAKEN);
      try {
        // A landing with no answer to give says nothing of the place: the next act goes from the
        // read as it stands, and its refusal reads the tree again. `advance` reads whether the
        // server's read shows the place, and the chain reads for it where it does not.
        chain.place =
          answer === null ? undefined : take(client, chain.issue, chain.node, { answer, body });
      } finally {
        advance(client, chain);
      }
    },
    (error: unknown) => {
      refuse(client, chain, error);
      advance(client, chain);
    }
  );
}

function sendDelete(
  client: QueryClient,
  chain: Chain,
  act: DeleteAct,
  request: WriteRequest<NodeDeleted>
): void {
  giveUpGraphRead(client, chain.issue);
  const sent = writesOf(client).run(writeOf(chain, CONTROL_LABELS.edit_delete, request));
  void sent.then(
    () => {
      chain.acts.shift();
      chain.reads = true;
      act.done(TAKEN);
      advance(client, chain);
    },
    (error: unknown) => {
      // The count moved: the confirm opens again with the server's count, and nothing more is
      // sent for it until the reader confirms that one.
      if (
        error instanceof ApiError &&
        error.code === DELETE_COUNT_MOVED &&
        error.count !== undefined
      ) {
        chain.acts.shift();
        act.done({ count: error.count, status: "count_moved" });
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
  const begun: Chain = { acts: [act], issue, node, place: undefined, reads: false };
  chains.set(id, begun);
  advance(client, begun);
}

function pressMove(
  client: QueryClient,
  issue: string,
  node: string,
  move: MovePress
): Promise<MoveOutcome> {
  const { promise, resolve } = Promise.withResolvers<MoveOutcome>();
  const { closed, entry, row, zoomRoot } = move;
  press(client, issue, node, { closed, done: resolve, entry, kind: "move", row, zoomRoot });
  return promise;
}

function pressDelete(
  client: QueryClient,
  issue: string,
  node: string,
  count: number
): Promise<DeleteOutcome> {
  const { promise, resolve } = Promise.withResolvers<DeleteOutcome>();
  press(client, issue, node, { count, done: resolve, kind: "delete" });
  return promise;
}

/**
 * Places the node of read id `node`, a new row's (R3), with the one `PATCH` of `body` - the place
 * `placement.ts` gave the row as `entry` made it - under the node's `placement_seq` as Graph's
 * held read of `issue` holds it, on the node's own chain, as a move goes (`PlaceOutcome`): a taken
 * answer is kept with the issue's taken moves and drawn over the server's read at its `parent`
 * and `after`, or at the place of `body` where the read holds no node that `after` names
 * (`heldRead`), and answered, a refusal draws the row's line (R8), and once the chain is empty
 * the outline reads are read again (R7).
 */
export function placeNode(
  client: QueryClient,
  issue: string,
  node: string,
  body: MoveBody,
  entry: NewEntry
): Promise<PlaceOutcome> {
  const { promise, resolve } = Promise.withResolvers<PlaceOutcome>();
  press(client, issue, node, { body, done: resolve, entry, kind: "place" });
  return promise;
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
  const busy = useCallback(
    (node: string) => stateOf(queryClient).chains.has(hashKey([key, node])),
    [key, queryClient]
  );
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

/** Has `listener` hear each change of the moves and placings the server took of each issue of
 *  `client` (`NodeWriteState.taken`): one taken, or dropped by a read of the server, told the
 *  issue whose list changed, until the answer is called. */
export function subscribeTaken(client: QueryClient, listener: (issue: string) => void): () => void {
  const { takenListeners } = stateOf(client);
  takenListeners.add(listener);
  return () => {
    takenListeners.delete(listener);
  };
}

/**
 * `answer`, an outline read of `issue` the page draws, as Graph draws it: where it is the read
 * Graph's cache entry holds (`serverRead`), with each move and placing the server took since that
 * read began written over it (`projected`), the same read while neither changes; any other
 * read - Conversation's - as the server answered it. The caller is drawn again at each change of
 * the issue's taken moves, as at each answer of the query it reads `answer` from.
 */
export function useTakenTree(
  issue: string,
  answer: TreeAnswer | undefined
): TreeAnswer | undefined {
  const client = useQueryClient();
  const state = stateOf(client);
  const subscribe = useCallback(
    (listener: () => void) => subscribeTaken(client, listener),
    [client]
  );
  const taken = useSyncExternalStore(subscribe, () => takenOf(state, issue));
  if (answer === undefined || answer !== serverRead(client, issue)) return answer;
  return projected(answer, taken);
}
