import type { AskThreadRow, CommentThreadRow, MessageThreadRow } from "@legion/contracts";

import type {
  AskRead,
  AskThread,
  CommentWithTrees,
  InboxRow,
  MessageWithTrees,
  MyReplyRow,
  MyReplyThreadRow,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { isDecisionAsk } from "../inbox/ask-decision";
import { buildIssuePath } from "../refs/page-routes";

export type IssuePriorities = Required<
  Pick<InboxRow, "priority" | "priority_from" | "resolved_priority">
>;

export interface IssueOfThreads extends IssuePriorities {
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
  readonly rows: readonly MyReplyRow[];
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

export function withIssuePriority(issue: IssuePriorities, thread: MyReplyRow): MyReplyRow {
  return { ...thread, ...replyPrioritiesOf(issue) };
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
    const oldest = stream.reach ?? (last === undefined ? undefined : sourceAt(last));
    return stream.more && oldest !== undefined ? [{ at: oldest, index }] : [];
  });
  const boundary = limits.reduce<string | undefined>(
    (latest, { at }) => (latest === undefined || compareTimestamps(at, latest) > 0 ? at : latest),
    undefined
  );
  const drawn = streams
    .flatMap((stream) => stream.sources)
    .filter(
      (source) => boundary === undefined || compareTimestamps(sourceAt(source), boundary) >= 0
    )
    .map((source) => ({ at: sourceAt(source), row: issueThreadRow(issue, source) }))
    .sort(
      (one, two) =>
        compareTimestamps(two.at, one.at) || one.row.thread_id.localeCompare(two.row.thread_id)
    );
  const seen = new Set<string>();
  const rows: MyReplyRow[] = [];
  for (const { row } of drawn) {
    if (seen.has(row.thread_id)) continue;
    seen.add(row.thread_id);
    const marked = marks.get(row.thread_id);
    rows.push(marked === undefined ? row : withIssuePriority(issue, marked));
  }
  return {
    boundary,
    next: limits.filter(({ at }) => at === boundary).map(({ index }) => index),
    rows,
  };
}
