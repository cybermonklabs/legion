import type { Issue, IssuePriority } from "@legion/contracts";
import {
  type Mutation,
  matchMutation,
  type Query,
  type QueryCacheNotifyEvent,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";
import { issuePatchRequest, type WriteRequest } from "../../api/client";
import { mergeIssue } from "../../api/issue-cache";
import {
  anyPendingMutation,
  findMutations,
  subscribeToMutationCache,
} from "../../api/pending-writes";
import { boardMoveMutationKey, inboxKey } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { pressThroughReads } from "../../api/read-bound";
import type { WritePress } from "../../components/focus-place";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import { placeInNewLanes } from "../project/board-lanes";
import type { BoardMoveVariables } from "../project/board-moves";
import { type Shape, shape } from "../writes/tab-storage";
import type { KeyedPress } from "../writes/useKeyedWrite";
import { writesOf } from "../writes/useWrites";
import { defineWriteKind, type KindStore } from "../writes/write-kind";
import { isLive, type Write, type WriteOutcome } from "../writes/write-rows";
import {
  answeredLooks,
  answeredMoments,
  cachedLook,
  cacheOf,
  everyField,
  fieldLook,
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
      return `${pick.issueKey} set to ${pick.value === null ? "no priority level" : `P${pick.value}`}`;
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

function placePicked(client: QueryClient, showings: readonly Showing[]): void {
  const picked = showings.filter(({ field }) => field === "priority");
  asOwnWrite(() => placeInNewLanes(client, new Set(picked.map(({ issueKey }) => issueKey))));
}

function showEverywhere(client: QueryClient, showings: readonly Showing[]): void {
  if (showings.length === 0) return;
  for (const query of client.getQueryCache().getAll()) {
    const data = query.state.data;
    const next = shownOn(client, query.queryKey, data, showings);
    if (next !== data) put(client, query.queryKey, next);
  }
  placePicked(client, showings);
}

interface Watch {
  readonly followed: Map<number, readonly IssueFieldPick[]>;
  readonly held: Map<string, Map<string, Showing>>;
  readonly live: Map<number, Write<IssueFieldPick>>;
  readonly moves: Map<BoardMove, readonly IssueFieldPick[]>;
  readonly unanswered: Map<string, number>;
  readonly waiting: Map<Query, string>;
  readonly writes: KindStore;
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
  writes: KindStore,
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
    const ofPick = row.kind === issueFieldWrite.name;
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

interface Confirmed {
  readonly at: number;
  readonly look: Look;
  readonly moment?: string | undefined;
  readonly firstSeenAt: number;
  readonly firstSeenByField?: Partial<Readonly<Record<IssueField, number>>>;
}

interface TimestampedAnswer extends Confirmed {
  readonly moment: string;
}

interface Answers {
  readonly landings: Map<string, Confirmed>;
  readonly reads: Map<string, ReadonlyMap<string, Confirmed>>;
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
  const firstSeenAt = ++clock;
  const { reads } = answersOf(client);
  const { queryHash, queryKey } = query;
  void query.promise?.then((data) => {
    if (client.getQueryCache().get(queryHash) !== query) return;
    const moments = answeredMoments(queryKey, data);
    const current = new Map<string, Confirmed>();
    for (const [issueKey, look] of answeredLooks(queryKey, data)) {
      current.set(issueKey, { at, look, moment: moments.get(issueKey), firstSeenAt });
    }
    for (const [issueKey, held] of reads.get(queryHash) ?? []) {
      if (!hasMoment(held)) continue;
      const next = current.get(issueKey);
      if (next === undefined || !hasMoment(next)) {
        current.set(issueKey, held);
        continue;
      }
      const order = compareTimestamps(next.moment, held.moment);
      const newest = order < 0 || (order === 0 && next.at < held.at) ? held : next;
      if (order !== 0) {
        current.set(issueKey, newest);
        continue;
      }
      const firstSeenByField = { ...newest.firstSeenByField };
      for (const field of everyField) {
        if (sameAnswerForField(field, held.look, next.look)) {
          firstSeenByField[field] = Math.min(seenAt(held, field), seenAt(next, field));
        }
      }
      current.set(issueKey, { ...newest, firstSeenByField });
    }
    reads.delete(queryHash);
    reads.set(queryHash, current);
  });
}

function hasMoment(answer: Confirmed | undefined): answer is TimestampedAnswer {
  return answer?.moment !== undefined && isTimestamp(answer.moment);
}

function seenAt(answer: Confirmed, field: IssueField): number {
  return answer.firstSeenByField?.[field] ?? answer.firstSeenAt;
}

function sameAnswerForField(field: IssueField, left: Look, right: Look): boolean {
  return (
    left.fields[field] === right.fields[field] &&
    (field !== "priority" ||
      (left.fields.priority_from === right.fields.priority_from &&
        left.fields.resolved_priority === right.fields.resolved_priority)) &&
    (field !== "repo" || left.fields.resolved_repo === right.fields.resolved_repo)
  );
}

function compareVersions(left: TimestampedAnswer, right: TimestampedAnswer): number {
  return compareTimestamps(left.moment, right.moment) || left.at - right.at;
}

function confirmedOf(
  client: QueryClient,
  of: Pick<IssueFieldPick, "field" | "issueKey">
): Confirmed | undefined {
  const kept = answers.get(client);
  if (kept === undefined) return undefined;
  const name = fieldName(of);
  const landed = kept.landings.get(name);
  let timestamped = hasMoment(landed) ? landed : undefined;
  let untimestamped: Confirmed | undefined;
  const versions: TimestampedAnswer[] = timestamped === undefined ? [] : [timestamped];
  let inbox: Confirmed | undefined;
  for (const read of kept.reads.values()) {
    const answer = read.get(of.issueKey);
    if (answer === undefined) continue;
    const { at, look: answered } = answer;
    if (
      of.field === "assignee" &&
      answered.waiting !== undefined &&
      (inbox === undefined || at >= inbox.at)
    ) {
      inbox = answer;
    }
    if (landed !== undefined && at < landed.at) continue;
    const look = fieldLook(answered, of.field);
    if (look === undefined) continue;
    const picked = { ...answer, look };
    if (hasMoment(picked)) {
      versions.push(picked);
      if (timestamped === undefined || compareVersions(picked, timestamped) >= 0) {
        timestamped = picked;
      }
    } else if (untimestamped === undefined || at >= untimestamped.at) {
      untimestamped = picked;
    }
  }
  let newest: Confirmed | undefined = timestamped ?? untimestamped ?? landed;
  if (timestamped !== undefined && untimestamped !== undefined) {
    const version = timestamped;
    const { field } = of;
    const firstSeenAt = versions.reduce(
      (first, each) => {
        const sameVersion = compareTimestamps(each.moment, version.moment) === 0;
        return sameVersion && sameAnswerForField(field, each.look, version.look)
          ? Math.min(first, seenAt(each, field))
          : first;
      },
      seenAt(version, field)
    );
    if (untimestamped.at > firstSeenAt) newest = untimestamped;
  }
  if (newest === undefined) {
    const shown = kept.shown.get(name);
    return shown === undefined ? undefined : { at: 0, look: shown, firstSeenAt: 0 };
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
      landings.set(name, {
        at,
        firstSeenAt: at,
        look: issueLook(field, issue),
        moment: issue.updated_at,
      });
    }
  }
  return sets.map((pick) => {
    if (issue?.key === pick.issueKey) {
      return Object.hasOwn(issue, pick.field) ? landings.get(fieldName(pick)) : undefined;
    }
    const fields = { ...confirmedOf(client, pick)?.look.fields, ...pickLook(pick).fields };
    const landing = { at, look: { fields }, firstSeenAt: at };
    landings.set(fieldName(pick), landing);
    return landing;
  });
}

/** The press that each pick was made under. */
export const pickPresses = new WeakMap<IssueFieldPick, WritePress>();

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
  const shown = [...showings.values()];
  const next = shownOn(client, query.queryKey, data, shown);
  if (next !== data) put(client, query.queryKey, next);
  if (fetched) placePicked(client, shown);
}

function follow(client: QueryClient, watch: Watch): void {
  const fields = new Map<string, IssueFieldPick>();
  for (const pick of watchedFields(watch)) fields.set(fieldName(pick), pick);
  const { writes } = watch;
  for (const row of writes.rows()) {
    if (row.kind === issueFieldWrite.name || !isLive(row) || watch.followed.has(row.id)) continue;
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
  if (outcome.write.kind === issueFieldWrite.name) return;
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

function begin(client: QueryClient, writes: KindStore): Watch {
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

export const issueFieldWrite = defineWriteKind<IssueFieldPick>({
  kept: keptPick,
  landed: (client, write, answer) => {
    const watch = watchOf(client);
    watch.live.delete(write.id);
    const { detail } = write;
    const [landing] = confirmLanding(client, answer, [detail], ++clock);
    if (answer !== null && answer !== undefined) {
      asOwnWrite(() => mergeIssue(client, answer as Issue));
    }
    if (showNewestOr(client, watch, detail, landing?.look)) {
      if (landing !== undefined) holdReads(client, watch, detail, landing);
      pressThroughReads(client, pickPresses.get(detail) ?? null, () =>
        readAgain(client, detail.issueKey)
      );
    }
  },
  name: "issue-field",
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
    const { detail } = write;
    const back = () => putBack(client, watch, detail);
    if (detail.field === "priority") {
      pressThroughReads(client, pickPresses.get(detail) ?? null, back);
    } else back();
  },
});
