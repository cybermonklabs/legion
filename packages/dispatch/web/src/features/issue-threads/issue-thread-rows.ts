import type {
  AskRead,
  AskThread,
  AskThreadRow,
  CommentThreadRow,
  CommentWithTrees,
  DispatchEvent,
  InboxRow,
  MessageThreadRow,
  MessageWithTrees,
  MyReplyRow,
  MyReplyThreadRow,
} from "@legion/contracts";

import type { IssueCheckIn } from "../../api/client";
import { compareTimestamps } from "../../lib/timestamps";
import { isDecisionAsk } from "../inbox/ask-decision";
import { isViewer } from "../refs/actor";
import { buildIssuePath } from "../refs/page-routes";
import { writtenEntry } from "./thread-events";

export type IssuePriorities = Required<
  Pick<InboxRow, "priority" | "priority_from" | "resolved_priority">
>;

export interface IssueOfThreads extends IssuePriorities {
  readonly checkIn?: IssueCheckIn | null | undefined;
  readonly key: string;
  readonly title: string;
}

function prioritiesOf({ priority, priority_from, resolved_priority }: IssuePriorities) {
  return { priority, priority_from, resolved_priority };
}

function replyPrioritiesOf(issue: IssuePriorities) {
  return { ...prioritiesOf(issue), priority: issue.priority ?? undefined };
}

export type AskSource = Pick<
  AskThreadRow,
  | "approval"
  | "author"
  | "block_artifact"
  | "block_id"
  | "created_at"
  | "edited_at"
  | "id"
  | "last_activity_at"
  | "question"
> & { readonly thread: { readonly replies: readonly CommentWithTrees[] | null } };

export type IssueThreadSource =
  | { readonly kind: "ask"; readonly row: AskSource }
  | { readonly kind: "comment"; readonly row: CommentThreadRow }
  | { readonly kind: "message"; readonly row: MessageThreadRow };

export interface IssueThreadStream {
  readonly more: boolean;
  readonly reach?: string | undefined;
  readonly sources: readonly IssueThreadSource[];
}

export interface IssueThreads {
  readonly boundary: string | undefined;
  readonly next: readonly number[];
  readonly positions: readonly string[];
  readonly rows: readonly MyReplyRow[];
  readonly unreached: number;
}

export function threadPosition(at: string, id: string): string {
  return `${at},${id}`;
}

export function comparePositions(one: string, two: string): number {
  const [oneAt = "", oneId = ""] = one.split(",", 2);
  const [twoAt = "", twoId = ""] = two.split(",", 2);
  return compareTimestamps(oneAt, twoAt) || (oneId < twoId ? -1 : oneId > twoId ? 1 : 0);
}

interface Turn {
  readonly author: MyReplyRow["reply"]["author"];
  readonly body: string;
  readonly created_at: string;
  readonly id: string;
}

export function firstLine(text: string): string {
  return (
    text
      .split("\n")
      .map((line) => line.trim())
      .find((line) => line !== "") ?? ""
  );
}

function newest<T extends { readonly created_at: string }>(turns: readonly T[]): T | undefined {
  let found: T | undefined;
  for (const turn of turns) {
    if (found === undefined || compareTimestamps(turn.created_at, found.created_at) > 0) {
      found = turn;
    }
  }
  return found;
}

export function sourceAt(source: IssueThreadSource): string {
  return source.row.last_activity_at;
}

function sourceId(source: IssueThreadSource): string {
  switch (source.kind) {
    case "ask":
      return source.row.id;
    case "comment":
      return source.row.comment.id;
    case "message":
      return source.row.message.id;
  }
}

function sourceEntries(source: IssueThreadSource): string[] {
  switch (source.kind) {
    case "ask":
      return [source.row.id, ...(source.row.thread.replies ?? []).map((reply) => reply.id)];
    case "comment":
      return [source.row.comment.id, ...(source.row.replies ?? []).map((reply) => reply.id)];
    case "message":
      return [source.row.message.id, ...(source.row.replies ?? []).map((reply) => reply.id)];
  }
}

export function issueEventMarks(
  streams: readonly IssueThreadStream[],
  events: readonly DispatchEvent[] | undefined,
  lastRead: number | undefined,
  reader: string | undefined
): ReadonlyMap<string, number> {
  const marks = new Map<string, number>();
  if (events === undefined || lastRead === undefined || reader === undefined) return marks;
  const threadOf = new Map<string, string>();
  for (const stream of streams) {
    for (const source of stream.sources) {
      const thread = sourceId(source);
      for (const entry of sourceEntries(source)) threadOf.set(entry, thread);
    }
  }
  for (const event of events) {
    const entry = writtenEntry(event);
    const thread = entry === undefined ? undefined : threadOf.get(entry);
    if (thread === undefined || event.seq <= lastRead || isViewer(event.actor, reader)) continue;
    marks.set(thread, (marks.get(thread) ?? 0) + 1);
  }
  return marks;
}

export function sourcePosition(source: IssueThreadSource): string {
  return threadPosition(sourceAt(source), sourceId(source));
}

function lastTurn(root: Turn, replies: readonly Turn[] | null, at: string): MyReplyRow["reply"] {
  const last = newest(replies ?? []) ?? root;
  return {
    author: last.author,
    created_at: at,
    first_line: firstLine(last.body),
    id: last.id,
    kind: "reply",
  };
}

function checkInOf(issue: IssueOfThreads, thread: string): Pick<MyReplyRow, "check_in"> {
  if (issue.checkIn?.thread_id !== thread) return {};
  const { id, mark, next_due_at, state } = issue.checkIn;
  return { check_in: { id, mark, next_due_at, state } };
}

export function withIssue(issue: IssueOfThreads, thread: MyReplyRow): MyReplyRow {
  const row = { ...thread, ...replyPrioritiesOf(issue) };
  if (issue.checkIn === undefined) return row;
  const { check_in: _held, ...rest } = row;
  return { ...rest, ...checkInOf(issue, thread.thread_id) };
}

function postRow(
  issue: IssueOfThreads,
  kind: "comment" | "message",
  root: CommentWithTrees | MessageWithTrees,
  replies: readonly (CommentWithTrees | MessageWithTrees)[] | null,
  at: string
): MyReplyThreadRow {
  return {
    deleted_at: root.deleted_at ?? undefined,
    deleted_by: root.deleted_by ?? undefined,
    edited_at: root.edited_at ?? undefined,
    issue: { key: issue.key, title: issue.title },
    kind,
    ...replyPrioritiesOf(issue),
    ...checkInOf(issue, root.id),
    read_through: at,
    ref: buildIssuePath({ id: root.id, key: issue.key, kind }),
    reply: lastTurn(root, replies, at),
    root_author: root.author,
    subject: firstLine(root.body),
    thread_id: root.id,
    unread: false,
    unread_count: 0,
    version: 0,
  };
}

function askType(ask: AskSource): NonNullable<MyReplyRow["ask_type"]> {
  if (ask.approval !== undefined) return "approval";
  return isDecisionAsk(ask) ? "decision" : "question";
}

function askRow(issue: IssueOfThreads, ask: AskSource): MyReplyThreadRow {
  const at = ask.last_activity_at;
  const root: Turn = { ...ask, body: ask.question };
  return {
    ask_type: askType(ask),
    edited_at: ask.edited_at ?? undefined,
    issue: { key: issue.key, title: issue.title },
    kind: "ask",
    ...replyPrioritiesOf(issue),
    read_through: at,
    ref: buildIssuePath({ id: ask.id, key: issue.key, kind: "ask" }),
    reply: lastTurn(root, ask.thread.replies, at),
    root_author: ask.author,
    subject: firstLine(ask.question),
    thread_id: ask.id,
    unread: false,
    unread_count: 0,
    version: 0,
  };
}

const NO_THREAD: AskThread = {
  answers: null,
  claimant: null,
  edits: null,
  followers: null,
  replies: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

export function issueAskRow(issue: IssueOfThreads, ask: AskThreadRow): InboxRow {
  return {
    ...ask,
    issue: { assignee: null, key: issue.key, title: issue.title },
    ...prioritiesOf(issue),
    snoozed_until: null,
    thread: ask.thread ?? NO_THREAD,
  };
}

export function askReadRow(issue: IssueOfThreads, read: AskRead, at: string): InboxRow {
  const { ask, ...thread } = read;
  const last = newest(thread.replies ?? []);
  return issueAskRow(issue, {
    ...ask,
    last_activity_at: at,
    last_reply: last === undefined ? null : { author: last.author, created_at: last.created_at },
    thread,
  });
}

export function inboxAskThread(issue: IssueOfThreads, ask: InboxRow, at: string): MyReplyThreadRow {
  return askRow(issue, {
    approval: ask.approval ?? undefined,
    author: ask.author,
    block_artifact: ask.block_artifact,
    block_id: ask.block_id,
    created_at: ask.created_at,
    edited_at: ask.edited_at,
    id: ask.id,
    last_activity_at: at,
    question: ask.question,
    thread: { replies: ask.thread?.replies ?? null },
  });
}

export function issueThreadRow(issue: IssueOfThreads, source: IssueThreadSource): MyReplyThreadRow {
  switch (source.kind) {
    case "ask":
      return askRow(issue, source.row);
    case "comment": {
      const { comment, last_activity_at, replies } = source.row;
      const row = postRow(issue, "comment", comment, replies, last_activity_at);
      return comment.anchor === null ? row : { ...row, anchor: comment.anchor };
    }
    case "message": {
      const { last_activity_at, message, replies } = source.row;
      return postRow(issue, "message", message, replies, last_activity_at);
    }
  }
}

export function mergeIssueThreads(
  issue: IssueOfThreads,
  streams: readonly IssueThreadStream[],
  marks: ReadonlyMap<string, MyReplyRow>
): IssueThreads {
  const limits = streams.flatMap((stream, index) => {
    const last = stream.sources.at(-1);
    const reach = stream.reach ?? (last === undefined ? undefined : sourcePosition(last));
    return stream.more && reach !== undefined ? [{ index, reach }] : [];
  });
  const boundary = limits.reduce<string | undefined>(
    (latest, { reach }) =>
      latest === undefined || comparePositions(reach, latest) > 0 ? reach : latest,
    undefined
  );
  const read = streams
    .flatMap((stream) => stream.sources)
    .map((source) => ({ position: sourcePosition(source), source }))
    .sort((one, two) => comparePositions(two.position, one.position));
  const seen = new Set<string>();
  const positions: string[] = [];
  const rows: MyReplyRow[] = [];
  let unreached = 0;
  for (const { position, source } of read) {
    const id = sourceId(source);
    if (seen.has(id)) continue;
    seen.add(id);
    if (boundary !== undefined && comparePositions(position, boundary) < 0) {
      unreached += 1;
      continue;
    }
    positions.push(position);
    const marked = marks.get(id);
    rows.push(marked === undefined ? issueThreadRow(issue, source) : withIssue(issue, marked));
  }
  return {
    boundary,
    next: limits.filter(({ reach }) => reach === boundary).map(({ index }) => index),
    positions,
    rows,
    unreached,
  };
}
