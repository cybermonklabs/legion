/** The parts of the Inbox's answers that the thread, view and search families' entries share: an
 *  open question as `GET /api/v1/inbox` lists it, a thread row and an Agent row as
 *  `GET /api/v1/me/replies` lists them, and one exchange as
 *  `GET /api/v1/agents/{session_id}/messages` lists it. Each is the server's shape with the
 *  defaults those families' seeds leave (no priority, nobody asked by name, one follower), so an
 *  entry states only what its row makes different. It holds no entry of its own. */
import { type StubTreeName, textWithTree } from "../trees";
import type { AnswerComparison } from "../types";

/** A person as the author of a write. */
export interface UserAuthor {
  readonly kind: "user";
  readonly id: string;
  readonly proven: true;
}

/** An agent session as the author of a write: the title its origin recorded where it recorded
 *  one, and the person whose token wrote it where a personal token did. */
export interface SessionAuthor {
  readonly kind: "session";
  readonly id: string;
  readonly owner?: string;
  readonly origin?: { readonly session_title: string };
}

/** The author of a write: a person or an agent session. */
export type Author = UserAuthor | SessionAuthor;

export const alice: UserAuthor = { kind: "user", id: "alice", proven: true };

/** An agent session as an author, with the title its origin recorded where it recorded one. */
export function sessionAuthor(id: string, title?: string): SessionAuthor {
  return title === undefined
    ? { kind: "session", id }
    : { kind: "session", id, origin: { session_title: title } };
}

/** An ask's thread as the Inbox carries it while no one has written in it: its followers. */
export function quietThread(followers: readonly { session_id: string; since: string }[]) {
  return {
    replies: [],
    edits: [],
    answers: [],
    followers: [...followers],
    claimant: null,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

/** An open question on an issue, asked of no one by name, which the session that asked it
 *  follows: waiting on `person` unless a reply handed the turn back. */
export function openQuestion(o: {
  readonly id: string;
  readonly issueKey: string;
  readonly title: string;
  readonly question: StubTreeName;
  readonly author: Author;
  readonly created: string;
  readonly openedEvent: number;
  readonly assignee?: string;
  readonly person?: string;
  readonly priority?: number;
  readonly urgency?: "blocking" | "high" | "med" | "low";
  readonly waitingOn?: "human" | "agent";
}) {
  return {
    id: o.id,
    issue_key: o.issueKey,
    artifact_id: null,
    block_id: null,
    author: o.author,
    kind: "question" as const,
    ...textWithTree("question", o.question),
    multiple: false,
    urgency: o.urgency ?? "med",
    anchor: null,
    state: "open" as const,
    opened_event_id: o.openedEvent,
    created_at: o.created,
    referenced_by_count: 0,
    revision: 1,
    edited_at: null,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    waiting_on: o.waitingOn ?? "human",
    waiting_on_person: o.person ?? "alice",
    options: [],
    answer: null,
    issue: { key: o.issueKey, title: o.title, assignee: o.assignee ?? "alice" },
    priority: o.priority ?? null,
    resolved_priority: o.priority ?? null,
    priority_from: null,
    last_reply: null,
    snoozed_until: null,
    thread: quietThread(
      o.author.kind === "session" ? [{ session_id: o.author.id, since: o.created }] : []
    ),
  };
}

/** The two answers every approval request offers. */
const APPROVAL_OPTIONS = [
  {
    id: "b2",
    ...textWithTree("label", "inbox-reading-pane-option-approve"),
    ...textWithTree("description", "inbox-reading-pane-option-approve-description"),
  },
  {
    id: "b3",
    ...textWithTree("label", "inbox-reading-pane-option-request-changes"),
    ...textWithTree("description", "inbox-reading-pane-option-request-changes-description"),
  },
];

/** The session's request to approve version 1 of an issue's spec, its first, asked at `high`. */
export function approvalRow(o: {
  readonly id: string;
  readonly issueKey: string;
  readonly title: string;
  readonly specId: string;
  readonly question: StubTreeName;
  readonly created: string;
  readonly openedEvent: number;
  readonly sessionId: string;
  readonly priority?: number;
}) {
  const document = { artifact_id: o.specId, name: "spec.md", version: 1, requested_version: 1 };
  return {
    ...openQuestion({
      id: o.id,
      issueKey: o.issueKey,
      title: o.title,
      question: o.question,
      author: sessionAuthor(o.sessionId),
      created: o.created,
      openedEvent: o.openedEvent,
      urgency: "high",
      ...(o.priority === undefined ? {} : { priority: o.priority }),
    }),
    kind: "approval" as const,
    approval: { ...document, documents: [document] },
    approval_artifact: { project: "CORE", slug: "spec", name: "spec.md", primary: true },
    options: APPROVAL_OPTIONS,
  };
}

/** A decision block the reader wrote into an issue's spec, as the Inbox lists its question: no
 *  session follows it, and it offers the ledger first or the mirror first. */
export function decisionRow(o: {
  readonly id: string;
  readonly issueKey: string;
  readonly title: string;
  readonly specId: string;
  readonly blockId: string;
  readonly created: string;
  readonly openedEvent: number;
  readonly priority?: number;
}) {
  return {
    ...openQuestion({
      id: o.id,
      issueKey: o.issueKey,
      title: o.title,
      question: "inbox-reading-pane-decision-question",
      author: alice,
      created: o.created,
      openedEvent: o.openedEvent,
      ...(o.priority === undefined ? {} : { priority: o.priority }),
    }),
    block_id: o.blockId,
    block_artifact: { id: o.specId, slug: "spec", primary: true },
    options: [
      { id: "b2", ...textWithTree("label", "inbox-reading-pane-option-ledger-first") },
      { id: "b3", ...textWithTree("label", "inbox-reading-pane-option-mirror-first") },
    ],
  };
}

/** What a list of Inbox rows is read for at row `at`: which ask it is, of what kind, whose turn
 *  it is, and the question with its tree. */
export function askRowCompare(at: number): AnswerComparison[] {
  return [
    { kind: "value", pointer: `/${at}/id` },
    { kind: "value", pointer: `/${at}/kind` },
    { kind: "value", pointer: `/${at}/issue_key` },
    { kind: "value", pointer: `/${at}/waiting_on` },
    { kind: "value", pointer: `/${at}/question` },
    { kind: "value", pointer: `/${at}/question_tree` },
  ];
}

/** The fields of Inbox row `at` the server mints: when it was asked, and from when its asking
 *  session follows it (`follows` false for a row no session follows). */
export function askRowMinted(at: number, follows = true): string[] {
  return [
    `/${at}/created_at`,
    `/${at}/opened_event_id`,
    ...(follows ? [`/${at}/thread/followers/0/since`] : []),
  ];
}

/** The path a thread row's `ref` names: its root under its issue. */
function threadRef(kind: "comment" | "message" | "ask", issueKey: string, threadId: string) {
  const collection = kind === "comment" ? "comments" : kind === "message" ? "messages" : "asks";
  return `/issues/${issueKey}/${collection}/${threadId}`;
}

/** A Reply row's kind: an ask's thread carries its ask's type, and no other thread carries one, as
 *  the server's replies.go (`askThreadTypeOf`) writes `ask_type` on every ask row and on no other. */
type ReplyThreadKind =
  | { readonly kind: "comment" | "message" }
  | { readonly kind: "ask"; readonly askType: "question" | "decision" | "approval" };

/** A Reply row: a thread on an issue the reader wrote in, with its newest reply, unread past the
 *  reader's mark unless `read`. */
export function replyThreadRow(
  o: ReplyThreadKind & {
    readonly threadId: string;
    readonly issueKey: string;
    readonly issueTitle: string;
    readonly subject: StubTreeName;
    readonly replyId: string;
    readonly replyAuthor: Author;
    readonly firstLine: string;
    readonly replyAt: string;
    readonly rootAuthor: Author;
    readonly readThrough: string;
    readonly read?: boolean;
    readonly priority?: number;
    readonly project?: string;
  }
) {
  return {
    thread_id: o.threadId,
    kind: o.kind,
    ...(o.kind === "ask" ? { ask_type: o.askType } : {}),
    ref: threadRef(o.kind, o.issueKey, o.threadId),
    issue: { key: o.issueKey, title: o.issueTitle },
    // The issue's own priority, which the server writes only where the issue holds one.
    ...(o.priority === undefined ? {} : { priority: o.priority }),
    resolved_priority: o.priority ?? null,
    priority_from: null,
    project: o.project ?? "CORE",
    ...textWithTree("subject", o.subject),
    reply: {
      id: o.replyId,
      kind: "reply" as const,
      author: o.replyAuthor,
      first_line: o.firstLine,
      created_at: o.replyAt,
    },
    root_author: o.rootAuthor,
    read_through: o.readThrough,
    unread: o.read !== true,
    unread_count: o.read === true ? 0 : 1,
    version: 1,
  };
}

/** An Agent row: a one-off message the reader sent the session, with its one unread reply. */
export function agentThreadRow(o: {
  readonly threadId: string;
  readonly sessionId: string;
  readonly subject: StubTreeName;
  readonly replyId: string;
  readonly firstLine: string;
  readonly replyAt: string;
}) {
  return {
    thread_id: o.threadId,
    kind: "agent" as const,
    ref: `/agents/${o.sessionId}/live`,
    resolved_priority: null,
    priority_from: null,
    ...textWithTree("subject", o.subject),
    reply: {
      id: o.replyId,
      kind: "reply" as const,
      author: sessionAuthor(o.sessionId),
      first_line: o.firstLine,
      created_at: o.replyAt,
    },
    unread: true,
    unread_count: 1,
    unread_reply_ids: [o.replyId],
    session: { id: o.sessionId, name: o.sessionId },
  };
}

/** What a list of thread rows is read for at row `at`: which thread, of what kind, whether it is
 *  unread, and the subject with its tree. */
export function threadRowCompare(at: number): AnswerComparison[] {
  return [
    { kind: "value", pointer: `/rows/${at}/thread_id` },
    { kind: "value", pointer: `/rows/${at}/kind` },
    { kind: "value", pointer: `/rows/${at}/unread` },
    { kind: "value", pointer: `/rows/${at}/subject` },
    { kind: "value", pointer: `/rows/${at}/subject_tree` },
  ];
}

/** The times of thread row `at`, which the server mints: its newest reply's, and for a Reply row
 *  the reader's mark. */
export function threadRowMinted(at: number, agent = false): string[] {
  return [`/rows/${at}/reply/created_at`, ...(agent ? [] : [`/rows/${at}/read_through`])];
}

/** One exchange of the reader's with a session: the message, delivered by `delivery`, and the
 *  session's one reply. A Send the session took as a turn of its own carries `acceptedAt`. */
export function agentExchange(o: {
  readonly sessionId: string;
  readonly messageId: string;
  readonly body: StubTreeName;
  readonly created: string;
  readonly delivery: "aside" | "btw" | "steer";
  readonly envelope: string;
  readonly replyId: string;
  readonly replyBody: StubTreeName;
  readonly replyAt: string;
  readonly broadcastId?: string;
  readonly acceptedAt?: string;
}) {
  const target = `session:${o.sessionId}`;
  return {
    message: {
      id: o.messageId,
      issue_key: null,
      author: alice,
      ...textWithTree("body", o.body),
      target,
      in_reply_to: null,
      broadcast_id: o.broadcastId ?? null,
      created_at: o.created,
      edited_at: null,
      deleted_at: null,
      deleted_by: null,
      deliveries: [
        {
          message_id: o.messageId,
          attempt: 1,
          delivery: o.delivery,
          session_id: o.sessionId,
          envelope_id: o.envelope,
          duplicate: false,
          state: "sent" as const,
          error: null,
          reply_id: o.replyId,
          created_at: o.created,
          requested_by: alice,
          accepted_at: o.acceptedAt ?? null,
          accepted_as: o.acceptedAt === undefined ? null : ("user_turn" as const),
        },
      ],
      reply_block: null,
    },
    replies: [
      {
        id: o.replyId,
        issue_key: null,
        author: sessionAuthor(o.sessionId),
        ...textWithTree("body", o.replyBody),
        target,
        in_reply_to: o.messageId,
        broadcast_id: null,
        created_at: o.replyAt,
        edited_at: null,
        deleted_at: null,
        deleted_by: null,
        deliveries: [],
        reply_block: null,
      },
    ],
    unread: true,
  };
}
