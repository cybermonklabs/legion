/**
 * What a row of the Inbox is, now that the list holds two kinds of them.
 *
 * Every Inbox helper used to be typed on `InboxRow`, the open ask the server lists. The list
 * also holds the reader's own threads - a reply somebody wrote where they wrote, and an agent's
 * answer to a message they sent - which are `MyReplyRow`s from another route entirely. The two
 * share nothing but the fields the list sorts, groups, filters and draws by, so those fields are
 * read through the accessors below and nowhere else: the bar's counts, the grouping, the sort,
 * the selection and the row itself all ask the same seven questions of whichever row they hold.
 */

import type { InboxThreadKind } from "@legion/contracts";
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";

import type {
  ApprovalGateLine,
  Ask,
  AskUrgency,
  InboxRow,
  InboxThreadType,
  MyReplyRow,
  OpenAskOwner,
} from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import { issuePriority, type PriorityView } from "../issue/issue-priority";
import type { DispatchReferenceRoute } from "../refs/routes";
import { isDecisionAsk } from "./ask-decision";
import { askUrgency } from "./ask-urgency";

/** One row of the Inbox list: an open ask, or a thread of the reader's own. */
export type InboxListRow = { kind: "ask"; ask: InboxRow } | { kind: "thread"; thread: MyReplyRow };

/** The row's identity, and exactly what `?item=` carries: an ask by its own id, a thread by its
 *  kind and its thread id, so an ask and a thread can never collide in the address. A thread's
 *  is its kind whatever type it is drawn as, which is the id the dismiss route names it by
 *  (`INBOX_DISMISS_ROW_PREFIXES`). */
export function rowId(row: InboxListRow): string {
  if (row.kind === "ask") return row.ask.id;
  return `${threadKind(row.thread)}:${row.thread.thread_id}`;
}

/** When the row last had something written in it: the thread's own reply, or the ask's newest
 *  reply, falling back to the asking itself where nobody has replied. The sort's tiebreak and
 *  `newest` itself read this. */
export function rowLastActivityAt(row: InboxListRow): string {
  if (row.kind === "thread") return row.thread.reply.created_at;
  return row.ask.last_reply?.created_at ?? row.ask.created_at;
}

/** The owning issue's priority as the row shows it: the one the issue works at, with the issue
 *  it comes from where it inherits it (`issuePriority`), or none where there is none to show: a
 *  thread with no issue, an issue with no priority, and every Agent row. */
export function rowPriority(row: InboxListRow): PriorityView {
  if (row.kind === "ask") return issuePriority(row.ask);
  const thread = inboxThreadRow(row.thread);
  return issuePriority(thread.kind === "agent" ? { priority: null } : thread);
}

/** The ask's urgency. A thread has none at all - urgency is a property of a question - so the
 *  Urgency filter and grouping put every thread row under `none`. */
export function rowUrgency(row: InboxListRow): AskUrgency | null {
  return row.kind === "ask" ? askUrgency(row.ask.urgency) : null;
}

/** The server-computed approval gate, present only on rows that belong to an issue. */
export function rowApprovalGate(row: InboxListRow): readonly ApprovalGateLine[] | undefined {
  if (row.kind === "ask") {
    return row.ask.issue_key === null ? undefined : row.ask.approval_gate;
  }
  const thread = row.thread;
  return thread.kind === "agent" || thread.issue === undefined ? undefined : thread.approval_gate;
}

/** Which project the row belongs to, or null for a row that belongs to none: the thread's own
 *  project (an Agent row has none), and for an ask its `askProject`. */
export function rowProject(row: InboxListRow): string | null {
  if (row.kind === "ask") return askProject(row.ask);
  const thread = inboxThreadRow(row.thread);
  return thread.kind === "agent" ? null : (thread.project ?? null);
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
 * would be a second answer to the same question.
 */
export function rowAssignee(row: InboxListRow, viewer: string): string | null {
  return row.kind === "ask" ? askWaitingOnPerson(row.ask) : viewer;
}

/** What type of row this is, as the Type filter, the Type grouping and the row's own icon name
 *  it (`INBOX_THREAD_TYPES`): the type of the item the row starts from. An ask is a decision when
 *  it was written as a document's typed block, an approval when it is a document review, and a
 *  question otherwise - today's `askKind` rule, which named the row's badge before it named its
 *  icon. A thread takes the type of the item it starts from (`threadType`): an ask's thread its
 *  ask's, else a comment thread, an issue message thread or a message the reader sent an agent
 *  session. */
export function rowType(row: InboxListRow): InboxThreadType {
  if (row.kind === "thread") return threadType(row.thread);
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
