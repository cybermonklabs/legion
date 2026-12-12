import type {
  AskThread,
  InboxRow,
  IssueAskRow,
  MeInboxAgent,
  MeInboxEntry,
  MeInboxResponse,
  MyReplyRow,
  MyReplySession,
  OpenAsk,
  OpenAsksResponse,
} from "./dispatch-api.generated";
import type { INBOX_THREAD_KINDS, INBOX_THREAD_TYPES } from "./dispatch-api-constants";

/**
 * What a person and a session each have waiting: the narrowings and helpers the Inbox reads its
 * rows through, the closed sets its filters are written in, and what a dismissal carries back. Every
 * body the Inbox's routes answer is generated from the Go route table.
 */

/** One ask of `GET /api/v1/issues/{key}/asks?thread=1`: the issue's ask row plus the thread that
 *  renders the card whole without a fetch per ask. A reader asks for this shape by asking for
 *  the thread, so the thread is always there. */
export interface IssueAskThreadRow extends IssueAskRow {
  /** The card's initial thread; `["ask-thread", id]` remains its targeted live refresh. */
  readonly thread: AskThread;
}

/** One full-card row of `GET /api/v1/asks/open?thread=1`: the shared Inbox row and the
 *  compact open-ask fields that this read carries beside it. */
export type OpenAskThreadRow = InboxRow & OpenAsk;

/** The opt-in full-card answer, narrowed from the compact response the route declares. */
export type OpenAsksThreadResponse = Omit<OpenAsksResponse, "asks"> & {
  readonly asks: OpenAskThreadRow[] | null;
};

/** A Reply row of the Inbox, narrowed from the row `GET /api/v1/me/replies` answers: an ask's
 *  thread, a comment thread by its root, or an issue message thread by its root, which somebody
 *  else has written in. The route answers one row shape for both kinds and says which it is in
 *  `kind` (`MyReplyRow`, generated), so what this adds is what a row of this kind always carries:
 *  `read_through`, the caller's read mark on the thread (`user_threads.read_through` is not null,
 *  and a thread they have never read is marked at the moment it became theirs), and `version`,
 *  the row's own version, which `user_threads_record` increments on every write somebody else
 *  makes in the thread and which a dismissal of the row is held to (`InboxDismissSeenReply`). */
export interface MyReplyThreadRow extends MyReplyRow {
  readonly kind: "ask" | "comment" | "message";
  readonly read_through: string;
  readonly version: number;
}

/** An Agent row of the Inbox, narrowed the same way: one of the caller's one-off messages to an
 *  agent session, with a reply from that session. It is on no issue and in no document, so it
 *  carries no owner, no priority, no project, no anchor and no read mark - its replies are read
 *  by id, which is why `session`, the session the thread was sent to, and `unread_reply_ids`,
 *  the ids the row drew as unread, are the two a row of this kind always carries. */
export interface MyReplyAgentRow extends MyReplyRow {
  readonly kind: "agent";
  readonly session: MyReplySession;
  readonly unread_reply_ids: string[];
}

/** An Agent row of the one read, narrowed as `inboxThreadRow` narrows one of
 *  `GET /api/v1/me/replies`, with the conversation it draws beside it. */
export type MeInboxAgentRow = MeInboxAgent & MyReplyAgentRow;

/** The row the page draws for one entry of `GET /api/v1/me/inbox`, by which of its three it
 *  carries: the Inbox's ask row, a Reply row or an Agent row. An entry carries at most one, and
 *  one the page draws no row for - a mention of the person, their own write nobody answered -
 *  carries none. */
export type InboxEntryRow =
  | { readonly kind: "ask"; readonly ask: InboxRow }
  | { readonly kind: "thread"; readonly thread: MyReplyThreadRow }
  | { readonly kind: "agent"; readonly agent: MeInboxAgentRow }
  | { readonly kind: "none" };

/** `entry`'s row, as the shape its own field names. The route answers the three as optional
 *  fields of one entry schema, so this is the one place a surface tells them apart. */
export function inboxEntryRow(entry: MeInboxEntry): InboxEntryRow {
  if (entry.ask !== undefined) return { kind: "ask", ask: entry.ask };
  if (entry.thread !== undefined)
    return { kind: "thread", thread: entry.thread as MyReplyThreadRow };
  if (entry.agent !== undefined) return { kind: "agent", agent: entry.agent as MeInboxAgentRow };
  return { kind: "none" };
}

/** The ask rows an answer of `GET /api/v1/me/inbox` carries, in its own order: none for no
 *  answer. */
export function meInboxAsks(answer: Pick<MeInboxResponse, "entries"> | undefined): InboxRow[] {
  return (answer?.entries ?? []).flatMap((entry) => {
    const row = inboxEntryRow(entry);
    return row.kind === "ask" ? [row.ask] : [];
  });
}

/** The Reply or Agent row `entry` carries, or undefined for an entry with neither. */
export function inboxEntryThread(entry: MeInboxEntry): MyReplyRow | undefined {
  const row = inboxEntryRow(entry);
  return row.kind === "thread" ? row.thread : row.kind === "agent" ? row.agent : undefined;
}

/** The Reply and Agent rows an answer of `GET /api/v1/me/inbox` carries, in its own order: none
 *  for no answer. */
export function meInboxThreads(answer: Pick<MeInboxResponse, "entries"> | undefined): MyReplyRow[] {
  return (answer?.entries ?? []).flatMap((entry) => {
    const thread = inboxEntryThread(entry);
    return thread === undefined ? [] : [thread];
  });
}

/** The states `GET /api/v1/me/replies`'s `?state=` reads the caller's threads in: `unread`, the
 *  default and the Inbox count's own read, which answers the rows somebody else has written in
 *  since they read them; `inbox`, every row in their Inbox, read or not, less what they have
 *  dismissed; and `dismissed`, what they dismissed out of it, newest dismissal first. A thread
 *  stays in the Inbox, read or not, until it is dismissed (`InboxDismissRequest`). */
export const INBOX_LIST_STATES = ["unread", "inbox", "dismissed"] as const;
export type InboxListState = (typeof INBOX_LIST_STATES)[number];

export type InboxThreadKind = (typeof INBOX_THREAD_KINDS)[number];

export type InboxThreadType = (typeof INBOX_THREAD_TYPES)[number];

/** A priority the Inbox's Mark all read narrows to: `P0` to `P3` as the Inbox's filter writes
 *  them, or `none` for a thread whose issue carries no priority, a thread on a project document,
 *  which has no issue, and an Agent thread, which has neither. */
export type MarkInboxReadPriority = "P0" | "P1" | "P2" | "P3" | "none";

/** What a dismissal carries for one Reply row: the row's own version as
 *  `GET /api/v1/me/replies` answered it (`MyReplyThreadRow.version`), and nothing else - a
 *  `reply:` row is one `user_threads` row, and that row's version is the whole of what the page
 *  drew of it. */
export interface InboxDismissSeenReply {
  readonly version: number;
}

/** What a dismissal carries for one Agent row, which has no `user_threads` row and so no version:
 *  the two things the page drew of its thread, as `GET /api/v1/me/replies` answered them. */
export interface InboxDismissSeenAgent {
  /** The newest session reply the row showed, which is that row's `reply.id`. */
  readonly newest_reply: string;
  /** The ids the row drew as unread, which is that row's `unread_reply_ids`; empty on a read
   *  row. */
  readonly unread_replies: string[];
}

/** One entry of `InboxDismissRequest.seen_replies`, whichever kind of row it is keyed by. The
 *  route reads each entry in the shape its own row's kind takes and refuses it in its own words,
 *  so it holds them unparsed (`inboxDismissRequest.SeenReplies`) and the document types the map's
 *  values as bytes of their own; these two shapes are what each one must be. */
export type InboxDismissSeen = InboxDismissSeenReply | InboxDismissSeenAgent;
