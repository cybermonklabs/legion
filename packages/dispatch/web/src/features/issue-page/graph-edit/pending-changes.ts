import type { NodeMoved } from "@legion/contracts";
import { hashKey, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useCallback, useSyncExternalStore } from "react";

import { outlineQuery, type TreeAnswerNode } from "../tree-read/tree-read";
import type { Entry, MoveBody, MoveEntry } from "./placement";

/**
 * The changes Graph's outline draws over Graph's read as the server answered it (this issue's R1
 * and R2, its Design's "The pending changes"): each change from its press until its answer
 * (`pending`), and each answer the server gave that no read of the outline since holds (`taken`).
 * The page draws Graph's held read - the server's read with the taken answers written over it -
 * and the pending changes over that (`node-writes.ts`' `heldRead`, `drawnRead`), so a refusal
 * takes out its own node's change and no other, and the held read stays the server's state, which
 * each act plans its body on at its turn. A change is a move or a placing, drawn at a place
 * (`"place"`), or a delete, drawn as its node cut out (`"cut"`); the server's answer to a delete
 * it took, and to a write of a node it holds no more (`409 NODE_GONE`, 404), is a cut too.
 *
 * One record for each query client and issue, replaced at each change and never changed in place,
 * holds both lists, and each change replaces it once and tells each listener once: a taken answer
 * goes in and the pending change it settles goes out in one change (`takeAnswer`, `takeCut`), so
 * no render draws the row twice or at its held place between them, whatever React batches. A hook
 * holds one record for one state (`useIssueChanges`).
 *
 * A leaf module: `node-writes.ts` changes the store and the outline reads it, and each imports
 * this module, which imports neither, since the lint forbids an import cycle.
 */

/** A move or a new row's placing the server took, kept until a read of Graph's outline that began
 *  after it was taken answers (`trustServerReads`): the read id of its node (`node`), the server's
 *  answer, null where the write landed with no answer to give, the body that asked for it, and the
 *  number the store gave it as it was taken (`at`). A placing carries the node as the prose read
 *  gave it (`held`), which Graph's read may not hold: the page writes it at its place all the same.
 *  So does the place where the server keeps a new row whose placing it refused: under the parent
 *  the prose read gives it, last in its band, with no answer. */
export interface TakenMove {
  readonly kind: "place";
  readonly node: string;
  readonly answer: NodeMoved | null;
  readonly body: MoveBody;
  readonly at: number;
  readonly held?: TreeAnswerNode;
}

/** A node the server holds no more, kept as a move is: one whose delete it took, or one a write
 *  was refused for as gone (`409 NODE_GONE`, 404). The page draws its read without the node until
 *  a read that began after it answers, and that read holds no such node. */
export interface TakenCut {
  readonly kind: "cut";
  readonly node: string;
  readonly at: number;
}

/** What the server took or said of a node that no read of Graph's outline since holds. */
export type TakenEntry = TakenMove | TakenCut;

/** The entries whose change the page draws at a place: the four moves, and the placing of the new
 *  row New row below or New row under made. */
export type PlaceEntry = MoveEntry | Extract<Entry, "new_below" | "new_under">;

/** A move or a placing drawn from its press until its answer: its id in the store (`id`), the
 *  read id of its node, the entry pressed, and the body drawn, absent `after` and null `after`
 *  being two places. `provisional` marks a body made where the place stands past the loaded pages,
 *  from the pages the page holds as if they held every sibling: drawn and never sent, and made
 *  again once those pages are read or at its turn (`node-writes.ts`' `readForPending`). A placing
 *  carries the node as the prose read gave it (`held`), drawn at its place where Graph's read does
 *  not hold it. */
export interface PendingMove {
  readonly kind: "place";
  readonly id: number;
  readonly node: string;
  readonly entry: PlaceEntry;
  readonly body: MoveBody;
  readonly provisional: boolean;
  readonly held?: TreeAnswerNode;
}

/** A delete drawn from its confirm's press until its answer, its node cut out of the drawing: its
 *  id in the store and the read id of its node. */
export interface PendingCut {
  readonly kind: "cut";
  readonly id: number;
  readonly node: string;
}

/** A change drawn from its press until its answer. */
export type PendingChange = PendingMove | PendingCut;

/** One issue's changes, in the order taken and in the order pressed: one record for one state. */
export interface IssueChanges {
  readonly taken: readonly TakenEntry[];
  readonly pending: readonly PendingChange[];
}

/** The changes of one client: one record by issue; by issue, the number the last read of Graph's
 *  outline took as it began (`trustServerReads`); the listeners (`subscribeChanges`); and the last
 *  number given to a taken entry, a pending change or a read's start, one more each time. */
interface ChangesState {
  readonly issues: Map<string, IssueChanges>;
  readonly started: Map<string, number>;
  readonly listeners: Set<(issue: string) => void>;
  seq: number;
}

const states = new WeakMap<QueryClient, ChangesState>();

/** No change of an issue: one record while none is pending or kept. */
const NO_CHANGES: IssueChanges = { pending: [], taken: [] };

/** `client`'s state, made on its first use, which then hears each read of Graph's outline in the
 *  cache (`trustServerReads`). */
function stateOf(client: QueryClient): ChangesState {
  let state = states.get(client);
  if (state === undefined) {
    state = { issues: new Map(), listeners: new Set(), seq: 0, started: new Map() };
    states.set(client, state);
    trustServerReads(client, state);
  }
  return state;
}

/** The changes of `issue` under `client` (`IssueChanges`), the same record while none changes. */
export function changesOf(client: QueryClient, issue: string): IssueChanges {
  return stateOf(client).issues.get(issue) ?? NO_CHANGES;
}

/** Puts `next` in place of `issue`'s record and tells each listener once. */
function replace(state: ChangesState, issue: string, next: IssueChanges): void {
  if (next.pending.length === 0 && next.taken.length === 0) state.issues.delete(issue);
  else state.issues.set(issue, next);
  for (const listener of [...state.listeners]) listener(issue);
}

/** `pending` without the changes `ids` names: `pending` itself where it holds none of them, so a
 *  list no change left keeps its identity. */
function without(
  pending: readonly PendingChange[],
  ids: readonly number[]
): readonly PendingChange[] {
  const kept = pending.filter((change) => !ids.includes(change.id));
  return kept.length === pending.length ? pending : kept;
}

/** Draws `change` over `issue`'s held read from now until its answer, last among the issue's
 *  pending changes, and answers the id it took. */
export function addPending(
  client: QueryClient,
  issue: string,
  change: Omit<PendingMove, "id"> | Omit<PendingCut, "id">
): number {
  const state = stateOf(client);
  state.seq += 1;
  const id = state.seq;
  const now = changesOf(client, issue);
  replace(state, issue, { ...now, pending: [...now.pending, { ...change, id }] });
  return id;
}

/** Draws the pending move `id` of `issue` at `body`, a body that goes, no longer provisional: the
 *  one its act made at its turn, where it names another place than the one drawn. Nothing where
 *  no such move is pending. */
export function repointPending(
  client: QueryClient,
  issue: string,
  id: number,
  body: MoveBody
): void {
  const now = changesOf(client, issue);
  if (!now.pending.some((change) => change.id === id && change.kind === "place")) return;
  const pending = now.pending.map((change) =>
    change.id === id && change.kind === "place" ? { ...change, body, provisional: false } : change
  );
  replace(stateOf(client), issue, { ...now, pending });
}

/** Keeps `entry` last among `issue`'s taken entries and takes the pending changes `settles` names
 *  out, in one change of the record. */
function keep(
  state: ChangesState,
  issue: string,
  entry: TakenEntry,
  settles: readonly number[]
): void {
  const now = state.issues.get(issue) ?? NO_CHANGES;
  replace(state, issue, { pending: without(now.pending, settles), taken: [...now.taken, entry] });
}

/** Keeps `taken`, the move or placing of its node the server took, last among `issue`'s, numbered
 *  next, and takes the pending changes `settles` names out, in one change of the record, and
 *  answers the entry. */
export function takeAnswer(
  client: QueryClient,
  issue: string,
  taken: Omit<TakenMove, "at">,
  settles: readonly number[]
): TakenMove {
  const state = stateOf(client);
  state.seq += 1;
  const entry: TakenMove = { ...taken, at: state.seq };
  keep(state, issue, entry, settles);
  return entry;
}

/** Keeps the cut of the node of read id `node` of `issue`, one the server holds no more - its
 *  delete taken, or a write of it refused as gone - last among the issue's taken entries,
 *  numbered next, and takes the pending changes `settles` names out, in one change of the record:
 *  the node's rows leave the drawing, or stay out of it, in the render of the answer. */
export function takeCut(
  client: QueryClient,
  issue: string,
  node: string,
  settles: readonly number[]
): void {
  const state = stateOf(client);
  state.seq += 1;
  keep(state, issue, { at: state.seq, kind: "cut", node }, settles);
}

/** Takes the pending changes `ids` names out of `issue`'s drawing, in one change of the record:
 *  their acts were refused or dropped. Nothing where none of them is pending. */
export function dropPending(client: QueryClient, issue: string, ids: readonly number[]): void {
  const now = changesOf(client, issue);
  const pending = without(now.pending, ids);
  if (pending !== now.pending) replace(stateOf(client), issue, { ...now, pending });
}

/** Has `client`'s cache tell `state` of each read of Graph's outline of an issue. A read that
 *  begins (a `fetch`) takes the next number (`ChangesState.started`). Once one answers - a
 *  `success` that no `setQueryData` wrote (`manual`) - or the cache no longer holds that outline,
 *  each taken entry of the issue numbered before the last read began is dropped (`dropTaken`):
 *  that read holds the node where the server's walk stands it, or holds no node it took out. An
 *  entry taken while the read was out stays until a read that began after it answers. A next
 *  page's merge and an older comment page are written by `setQueryData`, and drop none. A pending
 *  change waits for its own answer whatever a read holds. */
function trustServerReads(client: QueryClient, state: ChangesState): void {
  client.getQueryCache().subscribe((event) => {
    const begins = event.type === "updated" && event.action.type === "fetch";
    const answers =
      event.type === "removed" ||
      (event.type === "updated" && event.action.type === "success" && !event.action.manual);
    if (!begins && !answers) return;
    // Graph's outline is a read of the tree's family: no other read's key is made and hashed.
    const [family, issue] = event.query.queryKey;
    if (family !== "issue-tree" || typeof issue !== "string") return;
    if (event.query.queryHash !== hashKey(outlineQuery(issue, "graph").queryKey)) return;
    if (begins) {
      state.seq += 1;
      state.started.set(issue, state.seq);
    } else {
      dropTaken(state, issue, state.started.get(issue) ?? 0);
    }
  });
}

/** Drops each taken entry of `issue` that `state` keeps numbered before `started`, the number a
 *  read of Graph's outline took as it began, and tells each listener where it drops any. */
function dropTaken(state: ChangesState, issue: string, started: number): void {
  const now = state.issues.get(issue) ?? NO_CHANGES;
  const taken = now.taken.filter((entry) => entry.at > started);
  if (taken.length !== now.taken.length) replace(state, issue, { ...now, taken });
}

/** Has `listener` hear each change of the changes of each issue of `client`: a change pressed,
 *  drawn elsewhere, taken, refused or dropped, or a taken one a read of the server dropped, told
 *  the issue whose record changed, until the answer is called. */
export function subscribeChanges(
  client: QueryClient,
  listener: (issue: string) => void
): () => void {
  const { listeners } = stateOf(client);
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Has `listener` hear each change of the changes of `issue` under `client`, and none of another
 *  issue's (`subscribeChanges`), until the answer is called. */
export function subscribeIssueChanges(
  client: QueryClient,
  issue: string,
  listener: () => void
): () => void {
  return subscribeChanges(client, (changed) => {
    if (changed === issue) listener();
  });
}

/** Nothing to stop hearing: the subscription of a caller that is drawn for no issue. */
const HEARS_NOTHING = (): void => undefined;

/** The changes of `issue` under the page's query client (`IssueChanges`): the caller is drawn
 *  again at each change of them, and holds one record for one state. None, and nothing heard,
 *  where `issue` is undefined: a caller drawn for an outline that is not Graph's. */
export function useIssueChanges(issue: string | undefined): IssueChanges {
  const client = useQueryClient();
  const subscribe = useCallback(
    (listener: () => void) =>
      issue === undefined ? HEARS_NOTHING : subscribeIssueChanges(client, issue, listener),
    [client, issue]
  );
  return useSyncExternalStore(subscribe, () =>
    issue === undefined ? NO_CHANGES : changesOf(client, issue)
  );
}
