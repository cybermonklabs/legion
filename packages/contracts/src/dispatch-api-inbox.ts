import type { AskThread, IssueAskRow } from "./dispatch-api.generated";
import type { INBOX_THREAD_KINDS, INBOX_THREAD_TYPES } from "./dispatch-api-constants";
import type { MyReplyRow, MyReplySession, MyThreadsV2 } from "./dispatch-api-v2";

export interface IssueAskThreadRow extends IssueAskRow {
  readonly thread: AskThread;
}

export interface MyRepliesResponse extends Omit<MyThreadsV2, "items" | "total"> {
  next_cursor?: string;
  rows: MyReplyRow[] | null;
  total: number;
}

export interface MyReplyThreadRow extends MyReplyRow {
  readonly kind: "ask" | "comment" | "message";
  readonly read_through: string;
  readonly version: number;
}

export interface MyReplyAgentRow extends MyReplyRow {
  readonly kind: "agent";
  readonly session: MyReplySession;
  readonly unread_reply_ids: string[];
}

export const INBOX_LIST_STATES = ["unread", "inbox", "dismissed"] as const;
export type InboxListState = (typeof INBOX_LIST_STATES)[number];

export type InboxThreadKind = (typeof INBOX_THREAD_KINDS)[number];

export type InboxThreadType = (typeof INBOX_THREAD_TYPES)[number];

export type MarkInboxReadPriority = "P0" | "P1" | "P2" | "P3" | "none";

export interface InboxDismissSeenReply {
  readonly version: number;
}

export interface InboxDismissSeenAgent {
  readonly newest_reply: string;
  readonly unread_replies: string[];
}

export type InboxDismissSeen = InboxDismissSeenReply | InboxDismissSeenAgent;
