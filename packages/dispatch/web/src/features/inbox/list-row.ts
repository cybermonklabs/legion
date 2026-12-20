/**
 * What a row of the Inbox is, now that the list holds more than one kind of them.
 *
 * Every Inbox helper used to be typed on `InboxRow`, the open ask the server lists. The list
 * also holds the reader's own threads - a reply somebody wrote where they wrote, and an agent's
 * answer to a message they sent - which are `MyReplyRow`s from another route entirely, and in
 * Done the asks the reader answered or replied to, from a third (`AnsweredAsk`). They share
 * nothing but the fields the list sorts, groups, filters and draws by, so those fields are read
 * through the accessors below and nowhere else: the bar's counts, the grouping, the sort, the
 * selection and the row itself all ask the same questions of whichever row they hold.
 */

import type { InboxThreadKind } from "@legion/contracts";
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";

import type {
  ApprovalGateLine,
  Ask,
  AskUrgency,
  InboxRow,
  InboxThreadType,
  MyAnswerRow,
  MyReplyRow,
  OpenAskOwner,
} from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import { issuePriority, type PriorityView } from "../issue/issue-priority";
import type { DispatchReferenceRoute } from "../refs/routes";
import { isDecisionAsk } from "./ask-decision";
import { askUrgency } from "./ask-urgency";

/**
 * An ask the reader answered or replied to, as a row of Done (`done.ts`): one row per ask, so an
 * ask whose thread the reader also dismissed is this one row, carrying that thread.
 */
export interface AnsweredAsk {
  /** Every answer and reply of the reader's on the ask that the answers read has loaded, newest
   *  first (`GET /api/v1/me/answers`): the row's record. Never empty. */
  readonly entries: readonly [MyAnswerRow, ...MyAnswerRow[]];
  /** When the reader last acted on the ask: the newest entry, or the dismissal of its thread
   *  where that came later. */
  readonly handledAt: string;
  /** The ask's id. */
  readonly id: string;
  /** Where the row stood when the reader pressed Change answer on it in this visit to Done, or
   *  undefined: the row keeps that place, and a newest answer later than it is the change the
   *  reader saved, whatever the loaded pages of the answers read still hold of the answer before
   *  it (`handledWord`). */
  readonly keptAt: string | undefined;
  /** The ask's reply thread while the reader has it dismissed, as the Dismissed read answers
   *  it: the row then carries that thread's Move to Inbox, and is that thread's row. */
  readonly thread: MyReplyRow | undefined;
}

/** One row of the Inbox list: an open ask, a thread of the reader's own, or in Done an ask the
 *  reader answered or replied to (`AnsweredAsk`). */
export type InboxListRow =
  | { kind: "answered"; answered: AnsweredAsk }
  | { kind: "ask"; ask: InboxRow }
  | { kind: "thread"; thread: MyReplyRow };

/** The id a thread's row carries: its route kind and its thread id, not its visible type. */
function threadRowId(thread: MyReplyRow): string {
  return `${threadKind(thread)}:${thread.thread_id}`;
}

/** The row's identity, and exactly what `?item=` carries: an ask by its own id, a thread by its
 *  kind and its thread id, so an ask and a thread can never collide in the address. A thread's
 *  id keeps its kind whatever type it is drawn as (`INBOX_DISMISS_ROW_PREFIXES`). An answered
 *  ask uses its ask's id, or its dismissed thread's id while it carries one, so Move to Inbox
 *  names the row it is drawn as (`dismissRow`). */
export function rowId(row: InboxListRow): string {
  if (row.kind === "ask") return row.ask.id;
  if (row.kind === "answered") {
    const { thread } = row.answered;
    return thread === undefined ? row.answered.id : threadRowId(thread);
  }
  return threadRowId(row.thread);
}

/** When the row last had something written in it: the thread's own reply, or the ask's newest
 *  reply, falling back to the asking itself where nobody has replied. The sort's tiebreak and
 *  `newest` itself read this. An answered ask's is the reader's newest act on it. */
export function rowLastActivityAt(row: InboxListRow): string {
  if (row.kind === "thread") return row.thread.reply.created_at;
  if (row.kind === "answered") return row.answered.handledAt;
  return row.ask.last_reply?.created_at ?? row.ask.created_at;
}

/** The owning issue's priority as the row shows it: the one the issue works at, with the issue
 *  it comes from where it inherits it (`issuePriority`), or none where there is none to show: a
 *  thread with no issue, an issue with no priority, and every Agent row. An answered ask shows its
 *  dismissed thread's, as that thread's own row did; one with no thread none, since the answers
 *  read carries none. */
export function rowPriority(row: InboxListRow): PriorityView {
  if (row.kind === "ask") return issuePriority(row.ask);
  if (row.kind === "answered") {
    const { thread } = row.answered;
    return thread === undefined
      ? issuePriority({ priority: null })
      : rowPriority({ kind: "thread", thread });
  }
  const thread = inboxThreadRow(row.thread);
  return issuePriority(thread.kind === "agent" ? { priority: null } : thread);
}

/** The ask's urgency. A thread has none at all - urgency is a property of a question - so the
 *  Urgency filter and grouping put every thread row under `none`, as they put an answered ask,
 *  which waits on nobody's answer now. */
export function rowUrgency(row: InboxListRow): AskUrgency | null {
  return row.kind === "ask" ? askUrgency(row.ask.urgency) : null;
}

/** The server-computed approval gate, present only on rows that belong to an issue. */
export function rowApprovalGate(row: InboxListRow): readonly ApprovalGateLine[] | undefined {
  if (row.kind === "ask") {
    return row.ask.issue_key === null ? undefined : row.ask.approval_gate;
  }
  const thread = row.kind === "answered" ? row.answered.thread : row.thread;
  return thread === undefined || thread.kind === "agent" || thread.issue === undefined
    ? undefined
    : thread.approval_gate;
}

/** Which project the row belongs to, or null for a row that belongs to none: the thread's own
 *  project (an Agent row has none), for an ask its `askProject`, and for an answered ask that of
 *  the issue or document its answers name. */
export function rowProject(row: InboxListRow): string | null {
  if (row.kind === "ask") return askProject(row.ask);
  if (row.kind === "answered") {
    const { owner } = row.answered.entries[0];
    if (owner.issue !== undefined) return issueProject(owner.issue.key);
    return owner.document?.project ?? null;
  }
  const thread = inboxThreadRow(row.thread);
  return thread.kind === "agent" ? null : (thread.project ?? null);
}

/** The issue the row belongs to, or undefined for a row of none: an ask's own, a thread's (an
 *  Agent row has none), and for an answered ask that of the issue its answers name. */
export function rowIssueKey(row: InboxListRow): string | undefined {
  if (row.kind === "ask") return row.ask.issue?.key ?? row.ask.issue_key ?? undefined;
  if (row.kind === "answered") return row.answered.entries[0].owner.issue?.key;
  const thread = inboxThreadRow(row.thread);
  return thread.kind === "agent" ? undefined : thread.issue?.key;
}

/** Which project an ask belongs to, or null for one that belongs to none: the project of its
 *  issue (`issueProject`, `lib/issue-key.ts`) or of the document it was asked on. */
export function askProject(ask: InboxRow): string | null {
  const issue = ask.issue?.key ?? ask.issue_key;
  if (issue !== null && issue !== undefined) return issueProject(issue);
  return ask.document?.project ?? null;
}

/**
 * The person an ask waits on, as the server resolved it (`waiting_on_person`, the one
 * expression `coalesce(a.asked_of, i.assignee, p.default_assignee)` every list reading an ask
 * shares): the explicit recipient, the assignee of its issue if no recipient is named,
 * and the default assignee of the ask's project - its issue's, or for an ask on a project
 * document that document's - while the issue holds nobody. Every project names a default, so
 * every question reaches somebody; null is what a server written before that rule sends, as an
 * absent field rather than an empty one.
 *
 * The web app does not work this out again: handing an ask on moves it between people without
 * touching the issue, so a second rule here would put the row in the wrong person's list. It
 * takes any ask, not just a row of the Inbox list, because the ask card asks the same question
 * of the asks the other reads answer with.
 */
export function askWaitingOnPerson(ask: Ask): string | null {
  const person = ask.waiting_on_person;
  return person === undefined || person === "" ? null : person;
}

/**
 * Who holds the row. An ask is held by the person it waits on (`askWaitingOnPerson`, the
 * server's own answer), a document ask included, which follows its explicit recipient or its
 * project's default. A thread is the reader's own - the route answers nobody else's -
 * so it is held by whoever is reading, which is why the viewer is an argument here rather than
 * something this module could look up: the Inbox has it already, and a helper that read it again
 * would be a second answer to the same question. An answered ask is the reader's own record, and
 * is held by the reader too; who it waits on now narrows it only when the Assignee filter names
 * somebody else (`inAssigneeFilter`).
 */
export function rowAssignee(row: InboxListRow, viewer: string): string | null {
  return row.kind === "ask" ? askWaitingOnPerson(row.ask) : viewer;
}

/** The person an answered ask waits on now, as the answers read names it (`waiting_on_person`),
 *  or null where it names nobody. */
export function answeredWaitingOn(answered: AnsweredAsk): string | null {
  const person = answered.entries[0].waiting_on_person;
  return person === undefined || person === "" ? null : person;
}

/** What type of row this is, as the Type filter, grouping and row icon name it
 *  (`INBOX_THREAD_TYPES`): the type of the item the row starts from. An ask is a decision when
 *  it was written as a document's typed block, an approval when it is a document review, and a
 *  question otherwise. A thread takes its starter's type (`threadType`), including the thread
 *  an answered row carries in Done. Without a thread, the answer history names its ask kind. */
export function rowType(row: InboxListRow): InboxThreadType {
  if (row.kind === "thread") return threadType(row.thread);
  if (row.kind === "answered") {
    const { thread } = row.answered;
    return thread === undefined
      ? row.answered.entries[0].ask_kind === "approval"
        ? "approval"
        : "question"
      : threadType(thread);
  }
  if (isDecisionAsk(row.ask)) return "decision";
  return row.ask.kind === "approval" ? "approval" : "question";
}

/** The type of the item `thread` starts from: an ask's thread the type of its ask, which the
 *  thread read works out by the rule above (`ask_type`) and which reads as a question where a
 *  server sends none, a comment thread or an issue message thread its kind, and a message the
 *  reader sent a session `agent`. */
export function threadType(thread: MyReplyRow): InboxThreadType {
  const row = inboxThreadRow(thread);
  if (row.kind === "agent") return "agent";
  if (row.kind === "ask") return row.ask_type ?? "question";
  return row.kind === "message" ? "message" : "comment";
}

/** The kind of row `thread` is, as the routes by kind name it: an Agent row, or a Reply row of
 *  any other type. */
export function threadKind(thread: MyReplyRow): InboxThreadKind {
  return thread.kind === "agent" ? "agent" : "reply";
}

/** One owner object for each issue and document a row names, by value: a read that answers
 *  again, or a row moved by one added or removed above it, names the same issue in a new object,
 *  and a reply drawn again only when its props change (`AskThread`'s `AskReply`) must still see
 *  one owner, or a long thread is drawn whole at each read. */
const owners = new Map<string, OpenAskOwner>();

/** The issue or project document a thread belongs to, or null for an Agent row, which belongs
 *  to neither: its thread is a message the reader sent a session. */
export function threadOwner(thread: MyReplyRow): OpenAskOwner | null {
  if (thread.kind === "agent") return null;
  const { document, issue } = thread;
  if (issue !== undefined) return keptOwner(`issue ${JSON.stringify(issue)}`, { issue });
  if (document === undefined) return null;
  return keptOwner(`document ${JSON.stringify(document)}`, { document });
}

/** The project document a thread's row names, the one object for its value (`threadOwner`), or
 *  undefined where the row names none. */
export function threadDocument(thread: MyReplyRow): MyReplyRow["document"] {
  const { document } = thread;
  if (document === undefined) return undefined;
  const owner = keptOwner(`document ${JSON.stringify(document)}`, { document });
  return "document" in owner ? owner.document : document;
}

function keptOwner(key: string, owner: OpenAskOwner): OpenAskOwner {
  const kept = owners.get(key);
  if (kept !== undefined) return kept;
  owners.set(key, owner);
  return owner;
}

/**
 * The `dispatch://` reference a thread row copies: the thread's own root, under its issue when
 * it has one and under its project document otherwise. An Agent row has none - its thread is a
 * message the reader sent a session, which no reference names - so it draws no copy control and
 * `y` does nothing on it. A message thread on a project document has none either: only asks and
 * comments are referenced under a document.
 */
export function threadReferenceRoute(row: MyReplyRow): DispatchReferenceRoute | undefined {
  const thread = inboxThreadRow(row);
  if (thread.kind === "agent") return undefined;
  const key = thread.issue?.key;
  if (key !== undefined) return { id: thread.thread_id, key, kind: thread.kind };
  const document = thread.document;
  if (document === undefined || thread.kind === "message") return undefined;
  return {
    item: { id: thread.thread_id, kind: thread.kind },
    kind: "document",
    project: document.project,
    slug: document.slug,
  };
}

/** The `dispatch://` reference an answered ask's row copies: the ask under its issue, or under
 *  its project document; none for an ask on neither. */
export function answeredReferenceRoute(answered: AnsweredAsk): DispatchReferenceRoute | undefined {
  const { owner } = answered.entries[0];
  if (owner.issue !== undefined) return { id: answered.id, key: owner.issue.key, kind: "ask" };
  const document = owner.document;
  if (document === undefined) return undefined;
  return {
    item: { id: answered.id, kind: "ask" },
    kind: "document",
    project: document.project,
    slug: document.slug,
  };
}
