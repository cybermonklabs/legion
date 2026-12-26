import {
  type Mutation,
  matchMutation,
  type Query,
  type QueryCacheNotifyEvent,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";

import { compareTimestamps, isTimestamp } from "../../lib/timestamps";

import { issuePatchRequest, type WriteRequest } from "../../api/client";
import { mergeIssue } from "../../api/issue-cache";
import {
  anyPendingMutation,
  findMutations,
  subscribeToMutationCache,
} from "../../api/pending-writes";
import { boardMoveMutationKey } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { Issue, IssuePriority } from "../../api/types";
import type { BoardMoveVariables } from "../project/board-moves";
import { type Shape, shape } from "../writes/tab-storage";
import type { KeyedPress } from "../writes/useKeyedWrite";
import {
  defineWriteKind,
  isLive,
  type Write,
  type WriteOutcome,
  type Writes,
  writesOf,
} from "../writes/write-store";
import {
  answeredLooks,
  answeredMoments,
  cachedLook,
  cacheOf,
  everyField,
  fieldLook,
  inboxKey,
  issueAnswer,
  issueLook,
  type Look,
  pickLook,
  type Showing,
  shownOn,
} from "./issue-field-looks";

export interface IssueFieldValues {
  readonly assignee: string | null;
  readonly due_date: string | null;
  readonly priority: IssuePriority | null;
  readonly repo: string | null;
}

export type IssueField = keyof IssueFieldValues;

export type IssueFieldPick = {
  readonly [K in IssueField]: {
    readonly field: K;
    readonly issueKey: string;
    readonly value: IssueFieldValues[K];
  };
}[IssueField];

const keptPick = shape.either(
  shape.record({
    field: shape.oneOf("assignee"),
    issueKey: shape.string,
    value: shape.nullable(shape.string),
  }),
  shape.record({
    field: shape.oneOf("due_date"),
    issueKey: shape.string,
    value: shape.nullable(shape.string),
  }),
  shape.record({
    field: shape.oneOf("priority"),
    issueKey: shape.string,
    value: shape.oneOf(0, 1, 2, 3, null),
  }),
  shape.record({
    field: shape.oneOf("repo"),
    issueKey: shape.string,
    value: shape.nullable(shape.string),
  })
) satisfies Shape<IssueFieldPick>;

export function pickLabel(pick: IssueFieldPick): string {
  switch (pick.field) {
    case "assignee":
      return `${pick.issueKey} assigned to ${pick.value ?? "nobody"}`;
    case "due_date":
      return pick.value === null
        ? `${pick.issueKey} with no due date`
        : `${pick.issueKey} due ${pick.value}`;
    case "priority":
      return `${pick.issueKey} set to ${pick.value === null ? "no priority" : `P${pick.value}`}`;
    case "repo":
      return `${pick.issueKey} on ${pick.value ?? "its project's repository"}`;
  }
}

export function pickRequest(pick: IssueFieldPick): WriteRequest<Issue> {
  switch (pick.field) {
    case "assignee":
      return issuePatchRequest(pick.issueKey, { assignee: pick.value });
    case "due_date":
      return issuePatchRequest(pick.issueKey, { due_date: pick.value });
    case "priority":
      return issuePatchRequest(pick.issueKey, { priority: pick.value });
    case "repo":
      return issuePatchRequest(pick.issueKey, { repo: pick.value });
  }
}

export function sameField(
  a: Pick<IssueFieldPick, "field" | "issueKey">,
  b: Pick<IssueFieldPick, "field" | "issueKey">
): boolean {
  return a.field === b.field && a.issueKey === b.issueKey;
}

let writing = false;

function asOwnWrite(change: () => void): void {
  writing = true;
  try {
    change();
  } finally {
    writing = false;
  }
}

function put(client: QueryClient, queryKey: QueryKey, data: unknown): void {
  asOwnWrite(() => client.setQueryData(queryKey, data));
}

function showEverywhere(client: QueryClient, showings: readonly Showing[]): void {
  if (showings.length === 0) return;
  for (const query of client.getQueryCache().getAll()) {
    const data = query.state.data;
    const next = shownOn(client, query.queryKey, data, showings);
    if (next !== data) put(client, query.queryKey, next);
  }
}

interface Watch {
  readonly followed: Map<number, readonly IssueFieldPick[]>;
  readonly held: Map<string, Map<string, Showing>>;
  readonly live: Map<number, Write<IssueFieldPick>>;
  readonly moves: Map<BoardMove, readonly IssueFieldPick[]>;
  readonly unanswered: Map<string, number>;
  readonly waiting: Map<Query, string>;
  readonly writes: Writes;
}

const watches = new WeakMap<QueryClient, Watch>();

function watching(watch: Watch): boolean {
  return watch.live.size > 0 || watch.followed.size > 0 || watch.moves.size > 0;
}

function fieldName(of: Pick<IssueFieldPick, "field" | "issueKey">): string {
  return `${of.issueKey} ${of.field}`;
}

function watchedFields(watch: Watch): IssueFieldPick[] {
  return [
    ...[...watch.live.values()].map((write) => write.detail),
    ...[...watch.followed.values()].flat(),
    ...[...watch.moves.values()].flat(),
  ];
}

function fieldIn(body: unknown, issueKey: string, field: IssueField): IssueFieldPick | undefined {
  if (typeof body !== "object" || body === null || !Object.hasOwn(body, field)) return undefined;
  const pick: unknown = { field, issueKey, value: Reflect.get(body, field) };
  return keptPick(pick) ? pick : undefined;
}

function pickIn(
  writes: Writes,
  write: Write,
  of: Pick<IssueFieldPick, "field" | "issueKey">
): IssueFieldPick | undefined {
  if (write.target !== `issue:${of.issueKey}`) return undefined;
  return fieldIn(writes.requestOf(write.id)?.body, of.issueKey, of.field);
}

type BoardMove = Mutation;

const boardMoves = boardMoveMutationKey("").slice(0, 1);

function moveChange(
  move: BoardMove
): { readonly input: unknown; readonly issueKey: string } | undefined {
  const press = move.state.variables;
  if (typeof press !== "object" || press === null) return undefined;
  const variables = (press as Partial<KeyedPress<unknown>>).variables;
  if (typeof variables !== "object" || variables === null) return undefined;
  const { input, key } = variables as { readonly [name in keyof BoardMoveVariables]?: unknown };
  return typeof key === "string" ? { input, issueKey: key } : undefined;
}

function movePicks(move: BoardMove): IssueFieldPick[] {
  const change = moveChange(move);
  if (change === undefined) return [];
  return everyField.flatMap((field) => {
    const pick = fieldIn(change.input, change.issueKey, field);
    return pick === undefined ? [] : [pick];
  });
}

function pendingMoves(client: QueryClient): BoardMove[] {
  return findMutations(client, { mutationKey: boardMoves, status: "pending" });
}

function listedProject(queryKey: QueryKey): string | undefined {
  const [head, list, project] = queryKey;
  if (head !== "issues" || list !== "project") return undefined;
  return typeof project === "string" ? project : undefined;
}

function moving(client: QueryClient, project: string): boolean {
  return anyPendingMutation(client, { mutationKey: boardMoveMutationKey(project) });
}

const WAITING = Number.POSITIVE_INFINITY;

export interface FieldWrite {
  readonly id: number | undefined;
  readonly live: boolean;
  readonly ofPick: boolean;
  readonly pick: IssueFieldPick;
  readonly rank: number;
}

export function fieldWritesOf(
  client: QueryClient,
  of: Pick<IssueFieldPick, "field" | "issueKey">
): FieldWrite[] {
  const { writes } = watchOf(client);
  const found: FieldWrite[] = [];
  for (const row of writes.rows()) {
    const pick = pickIn(writes, row, of);
    if (pick === undefined) continue;
    const ofPick = row.kind === KIND;
    found.push({ id: row.id, live: isLive(row), ofPick, pick, rank: row.joined });
  }
  for (const move of pendingMoves(client)) {
    if (!move.state.isPaused) continue;
    const pick = movePicks(move).find((each) => sameField(each, of));
    if (pick === undefined) continue;
    found.push({ id: undefined, live: true, ofPick: false, pick, rank: WAITING });
  }
  return found;
}

export function newerWriteOf(client: QueryClient, pick: Write<IssueFieldPick>): boolean {
  return fieldWritesOf(client, pick.detail).some((write) => write.live && write.rank > pick.joined);
}

export function waitingMoveOf(
  client: QueryClient,
  of: Pick<IssueFieldPick, "field" | "issueKey">
): boolean {
  return fieldWritesOf(client, of).some((write) => write.live && write.rank === WAITING);
}

function newestWrite(
  client: QueryClient,
  watch: Watch,
  of: Pick<IssueFieldPick, "field" | "issueKey">
): Showing | undefined {
  let newest: { readonly pick: IssueFieldPick; readonly rank: number } | undefined;
  for (const write of watch.live.values()) {
    if (!sameField(write.detail, of)) continue;
    if (newest === undefined || write.joined > newest.rank) {
      newest = { pick: write.detail, rank: write.joined };
    }
  }
  for (const write of fieldWritesOf(client, of)) {
    if (write.ofPick || !write.live || (newest !== undefined && write.rank < newest.rank)) {
      continue;
    }
    newest = write;
  }
  if (newest === undefined) return undefined;
  return { field: of.field, issueKey: of.issueKey, look: pickLook(newest.pick) };
}

function newestPicks(client: QueryClient, watch: Watch, issueKey?: string): Showing[] {
  const fields = new Map<string, IssueFieldPick>();
  for (const pick of watchedFields(watch)) {
    if (issueKey === undefined || pick.issueKey === issueKey) fields.set(fieldName(pick), pick);
  }
  return [...fields.values()].flatMap((pick) => {
    const showing = newestWrite(client, watch, pick);
    return showing === undefined ? [] : [showing];
  });
}

let clock = 0;
const sentAt = new WeakMap<Query, number>();

interface Read {
  readonly at: number;
  readonly looks: ReadonlyMap<string, Look>;
  // Each answer's own moment, by issue: two reads of one issue can land in an order of their own.
  readonly moments: ReadonlyMap<string, string>;
}

interface Confirmed {
  readonly at: number;
  readonly look: Look;
  readonly moment?: string | undefined;
}

interface Answers {
  readonly landings: Map<string, Confirmed>;
  readonly reads: Map<string, Read>;
  readonly shown: Map<string, Look>;
}

let answers = new WeakMap<QueryClient, Answers>();

function answersOf(client: QueryClient): Answers {
  let kept = answers.get(client);
  if (kept === undefined) {
    kept = { landings: new Map(), reads: new Map(), shown: new Map() };
    answers.set(client, kept);
  }
  return kept;
}

function keepAnswer(client: QueryClient, query: Query): void {
  const at = sentAt.get(query) ?? 0;
  const { reads } = answersOf(client);
  const { queryHash, queryKey } = query;
  void query.promise?.then((data) => {
    if (client.getQueryCache().get(queryHash) !== query) return;
    // An answer that arrives for a key the cache has already rejected, because it says something
    // older than the answer the key holds, must not become the answer a refusal puts back. Each
    // issue keeps the newest thing said about it on this key.
    const kept = reads.get(queryHash);
    const looks = new Map(answeredLooks(queryKey, data));
    const moments = new Map(answeredMoments(queryKey, data));
    for (const [issueKey, look] of kept?.looks ?? []) {
      const held = kept?.moments.get(issueKey);
      const fresh = moments.get(issueKey);
      if (held === undefined || !isTimestamp(held)) continue;
      if (fresh !== undefined && isTimestamp(fresh) && compareTimestamps(fresh, held) >= 0) continue;
      looks.set(issueKey, look);
      moments.set(issueKey, held);
    }
    reads.delete(queryHash);
    reads.set(queryHash, { at, looks, moments });
  });
}

/**
 * Which of two answers of one issue says the later thing. The issue's own clock decides, so the
 * order in which the reads happened to finish cannot put back what the issue has moved past; an
 * answer carrying no moment of its own, as an Inbox row does, cannot outrank one that carries a
 * later moment, and two answers that say nothing about their moments keep the order they had.
 */
function laterAnswer(
  at: number,
  moment: string | undefined,
  newest: { at: number; moment?: string | undefined }
): boolean {
  const mine = moment !== undefined && isTimestamp(moment) ? moment : undefined;
  const theirs =
    newest.moment !== undefined && isTimestamp(newest.moment) ? newest.moment : undefined;
  if (mine !== undefined && theirs !== undefined) {
    const told = compareTimestamps(mine, theirs);
    return told === 0 ? at >= newest.at : told > 0;
  }
  if (theirs !== undefined) return false;
  if (mine !== undefined) return true;
  return at >= newest.at;
}

function confirmedOf(
  client: QueryClient,
  of: Pick<IssueFieldPick, "field" | "issueKey">
): Confirmed | undefined {
  const kept = answers.get(client);
  if (kept === undefined) return undefined;
  const name = fieldName(of);
  let newest = kept.landings.get(name);
  let inbox: Confirmed | undefined;
  for (const { at, looks, moments } of kept.reads.values()) {
    const answered = looks.get(of.issueKey);
    if (answered === undefined) continue;
    const waits = of.field === "assignee" && answered.waiting !== undefined;
    if (waits && (inbox === undefined || at >= inbox.at)) inbox = { at, look: answered };
    // The issue's own clock ranks two answers of the same issue; the request's order ranks an
    // answer against a write, and against a read that started before it.
    const landed = kept.landings.get(name);
    // The boundary a successful write draws stands: an answer from a read that started before it
    // says nothing about what that write did.
    if (landed !== undefined && at < landed.at) continue;
    const moment = moments.get(of.issueKey);
    if (newest !== undefined && !laterAnswer(at, moment, newest)) continue;
    const look = fieldLook(answered, of.field);
    if (look !== undefined) newest = { at, look, moment };
  }
  if (newest === undefined) {
    const shown = kept.shown.get(name);
    return shown === undefined ? undefined : { at: 0, look: shown };
  }
  if (
    inbox === undefined ||
    newest.look.waiting !== undefined ||
    inbox.look.fields.assignee !== newest.look.fields.assignee
  ) {
    return newest;
  }
  return { ...newest, look: { ...newest.look, waiting: inbox.look.waiting } };
}

function confirmLanding(
  client: QueryClient,
  answer: unknown,
  sets: readonly IssueFieldPick[],
  at: number
): (Confirmed | undefined)[] {
  const { landings } = answersOf(client);
  const issue = issueAnswer(answer);
  if (issue !== undefined) {
    for (const field of everyField) {
      if (!Object.hasOwn(issue, field)) continue;
      const name = fieldName({ field, issueKey: issue.key });
      landings.set(name, { at, look: issueLook(field, issue) });
    }
  }
  return sets.map((pick) => {
    if (issue?.key === pick.issueKey) {
      return Object.hasOwn(issue, pick.field)
        ? { at, look: issueLook(pick.field, issue) }
        : undefined;
    }
    const fields = { ...confirmedOf(client, pick)?.look.fields, ...pickLook(pick).fields };
    const landing = { at, look: { fields } };
    landings.set(fieldName(pick), landing);
    return landing;
  });
}

function readAgain(client: QueryClient, issueKey: string): void {
  void client.invalidateQueries({ queryKey: ["issue", issueKey] });
  void client.invalidateQueries({ queryKey: ["issues"] });
  void client.invalidateQueries({ queryKey: inboxKey });
}

function holdReads(
  client: QueryClient,
  watch: Watch,
  of: Pick<IssueFieldPick, "field" | "issueKey">,
  record: Confirmed
): void {
  const name = fieldName(of);
  const showing: Showing = { field: of.field, issueKey: of.issueKey, look: record.look };
  for (const query of client.getQueryCache().getAll()) {
    if (
      query.state.fetchStatus === "idle" ||
      cacheOf(query.queryKey) === undefined ||
      (sentAt.get(query) ?? 0) >= record.at
    ) {
      continue;
    }
    const showings = watch.held.get(query.queryHash) ?? new Map<string, Showing>();
    showings.set(name, showing);
    watch.held.set(query.queryHash, showings);
  }
}

function showNewestOr(
  client: QueryClient,
  watch: Watch,
  of: Pick<IssueFieldPick, "field" | "issueKey">,
  fallback: Look | undefined
): boolean {
  const live = newestPicks(client, watch, of.issueKey);
  const newest = newestWrite(client, watch, of)?.look;
  const look = newest ?? fallback;
  showEverywhere(
    client,
    look === undefined ? live : [...live, { field: of.field, issueKey: of.issueKey, look }]
  );
  return newest === undefined;
}

function putBack(
  client: QueryClient,
  watch: Watch,
  of: Pick<IssueFieldPick, "field" | "issueKey">
): void {
  const record = confirmedOf(client, of);
  if (!showNewestOr(client, watch, of, record?.look)) return;
  if (record !== undefined) holdReads(client, watch, of, record);
  readAgain(client, of.issueKey);
}

function sent(client: QueryClient, watch: Watch, query: Query): void {
  sentAt.set(query, ++clock);
  const project = listedProject(query.queryKey);
  if (project !== undefined && moving(client, project)) watch.waiting.set(query, project);
  else watch.waiting.delete(query);
  watch.held.delete(query.queryHash);
}

function answered(client: QueryClient, watch: Watch, event: QueryCacheNotifyEvent): void {
  if (writing) return;
  const { query } = event;
  if (event.type === "removed") {
    watch.held.delete(query.queryHash);
    watch.waiting.delete(query);
    answers.get(client)?.reads.delete(query.queryHash);
    return;
  }
  if (event.type !== "updated") return;
  const { action } = event;
  if (action.type === "fetch" && !(client instanceof DispatchQueryClient)) {
    sent(client, watch, query);
  }
  const fetched = action.type === "success" && action.manual !== true;
  const drawn = action.type === "success" && cacheOf(query.queryKey) !== undefined;
  if (fetched && drawn) keepAnswer(client, query);
  if (watch.held.size === 0 && !watching(watch)) return;
  const givenUp = action.type === "setState" && query.state.fetchStatus === "idle";
  const held = watch.held.get(query.queryHash);
  if (held !== undefined && (fetched || givenUp || action.type === "error")) {
    watch.held.delete(query.queryHash);
  }
  if (!drawn) return;
  const data = query.state.data;
  const showings = new Map(fetched && held !== undefined ? held : []);
  for (const showing of newestPicks(client, watch)) showings.set(fieldName(showing), showing);
  const next = shownOn(client, query.queryKey, data, [...showings.values()]);
  if (next !== data) put(client, query.queryKey, next);
}

function follow(client: QueryClient, watch: Watch): void {
  const fields = new Map<string, IssueFieldPick>();
  for (const pick of watchedFields(watch)) fields.set(fieldName(pick), pick);
  const { writes } = watch;
  for (const row of writes.rows()) {
    if (row.kind === KIND || !isLive(row) || watch.followed.has(row.id)) continue;
    const sets = [...fields.values()].flatMap((of) => {
      const pick = pickIn(writes, row, of);
      return pick === undefined ? [] : [pick];
    });
    if (sets.length > 0) watch.followed.set(row.id, sets);
  }
  for (const move of pendingMoves(client)) {
    if (watch.moves.has(move)) continue;
    const sets = movePicks(move).filter((pick) => fields.has(fieldName(pick)));
    if (sets.length > 0) watch.moves.set(move, sets);
  }
}

function ended(client: QueryClient, watch: Watch, outcome: WriteOutcome): void {
  const followed = watch.followed.get(outcome.write.id) ?? [];
  watch.followed.delete(outcome.write.id);
  if (outcome.kind !== "landed") {
    for (const pick of followed) putBack(client, watch, pick);
    return;
  }
  if (outcome.write.kind === KIND) return;
  const at = ++clock;
  const { target } = outcome.write;
  if (outcome.answer === null && target !== undefined) {
    const moved = pendingMoves(client).some((move) => {
      const change = moveChange(move);
      return change !== undefined && target === `issue:${change.issueKey}`;
    });
    if (moved) watch.unanswered.set(target, at);
  }
  const issue = issueAnswer(outcome.answer);
  const onItsLine = issue !== undefined && target === `issue:${issue.key}`;
  const landings = confirmLanding(client, onItsLine ? outcome.answer : null, followed, at);
  for (const [index, pick] of followed.entries()) {
    const landing = landings[index];
    if (showNewestOr(client, watch, pick, landing?.look) && landing !== undefined) {
      holdReads(client, watch, pick, landing);
    }
  }
}

function landedMove(client: QueryClient, watch: Watch, move: BoardMove): void {
  const change = moveChange(move);
  if (change === undefined) return;
  const line = `issue:${change.issueKey}`;
  const at = watch.unanswered.get(line) ?? ++clock;
  watch.unanswered.delete(line);
  const followed = watch.moves.get(move) ?? [];
  const sets = movePicks(move).filter((pick) => !followed.some((each) => sameField(each, pick)));
  confirmLanding(client, null, sets, at);
}

function sendWaiting(client: QueryClient, watch: Watch): void {
  for (const [query, project] of watch.waiting) {
    if (moving(client, project)) continue;
    if (query.state.fetchStatus === "idle") watch.waiting.delete(query);
    else sent(client, watch, query);
  }
}

function begin(client: QueryClient, writes: Writes): Watch {
  const begun = watches.get(client);
  if (begun !== undefined) return begun;
  const watch: Watch = {
    followed: new Map(),
    held: new Map(),
    live: new Map(),
    moves: new Map(),
    unanswered: new Map(),
    waiting: new Map(),
    writes,
  };
  watches.set(client, watch);
  client.getQueryCache().subscribe((event) => answered(client, watch, event));
  if (client instanceof DispatchQueryClient) {
    client.onAttempt((queryHash) => {
      const query = client.getQueryCache().get(queryHash);
      if (query !== undefined) sent(client, watch, query);
    });
  }
  writes.subscribe(() => {
    if (!watching(watch)) return;
    if (!writing) showEverywhere(client, newestPicks(client, watch));
    follow(client, watch);
    if (watch.followed.size === 0) return;
    queueMicrotask(() => {
      const held = new Set(writes.rows().map((row) => row.id));
      for (const id of watch.followed.keys()) if (!held.has(id)) watch.followed.delete(id);
    });
  });
  writes.onOutcome((outcome) => ended(client, watch, outcome));
  subscribeToMutationCache(client, (event) => {
    const move: BoardMove | undefined = event.mutation;
    if (move === undefined || (event.type !== "updated" && event.type !== "removed")) return;
    const unanswered =
      event.type === "updated" && event.action.type === "success" && event.action.data === null;
    if (!unanswered && !watching(watch) && watch.waiting.size === 0) return;
    if (!matchMutation({ mutationKey: boardMoves }, move)) return;
    if (unanswered) landedMove(client, watch, move);
    if (watch.waiting.size > 0) sendWaiting(client, watch);
    if (!watching(watch)) return;
    if (event.type === "removed" || move.state.status !== "pending") watch.moves.delete(move);
    else follow(client, watch);
    if (!writing) showEverywhere(client, newestPicks(client, watch));
  });
  return watch;
}

function watchOf(client: QueryClient): Watch {
  return watches.get(client) ?? begin(client, writesOf(client));
}

const KIND = "issue-field";

export const issueFieldWrite = defineWriteKind<IssueFieldPick>({
  kept: keptPick,
  landed: (client, write, answer) => {
    const watch = watchOf(client);
    watch.live.delete(write.id);
    const { detail } = write;
    const [landing] = confirmLanding(client, answer, [detail], ++clock);
    if (answer !== null) asOwnWrite(() => mergeIssue(client, answer as Issue));
    if (showNewestOr(client, watch, detail, landing?.look)) {
      if (landing !== undefined) holdReads(client, watch, detail, landing);
      readAgain(client, detail.issueKey);
    }
  },
  name: KIND,
  opened: begin,
  reset: () => {
    answers = new WeakMap();
  },
  started: (client, write) => {
    const watch = watchOf(client);
    const { detail } = write;
    if (![...watch.live.values()].some((live) => sameField(live.detail, detail))) {
      const look = cachedLook(client, detail);
      const shown = look?.fields[detail.field];
      const unsaved = fieldWritesOf(client, detail).some(
        (other) => other.live && !other.ofPick && other.pick.value === shown
      );
      if (look !== undefined && !unsaved) answersOf(client).shown.set(fieldName(detail), look);
    }
    watch.live.set(write.id, write);
    follow(client, watch);
    showEverywhere(client, newestPicks(client, watch, detail.issueKey));
  },
  undone: (client, write) => {
    const watch = watchOf(client);
    if (!watch.live.delete(write.id)) return;
    putBack(client, watch, write.detail);
  },
});
