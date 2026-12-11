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
  Actor,
  ApprovalGateLine,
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
 * An ask the reader answered or replied to, as a row of Done (the panels design, 6.3), whose
 * thread the reader has not dismissed: a dismissed thread of an ask is that thread's own row,
 * which carries the same record (`done.ts`), so an ask stands in Done once.
 */
export interface AnsweredAsk {
  /** Every answer and reply of the reader's on the ask that the answers read has loaded, newest
   *  first (`GET /api/v1/me/answers`): the row's record. Never empty. Each carries what the
   *  Inbox narrows the ask by - its issue's priority, its urgency, the person it waits on and its
   *  decision block - read as the Inbox's own read reads an ask row. */
  readonly entries: readonly [MyAnswerRow, ...MyAnswerRow[]];
  /** The ask's id: the row's identity, as an open ask's row is its ask's. */
  readonly id: string;
  /** The Inbox's own row for the ask while the Inbox lists it - the ask itself, open again and
   *  waiting on the reader, or its thread, with a write of somebody else's - else undefined. The
   *  row then says "In Inbox". */
  readonly listed: InboxListRow | undefined;
}

/** One row of the Inbox list: an open ask, a thread of the reader's own, or in Done an ask the
 *  reader answered or replied to (`AnsweredAsk`). */
export type InboxListRow =
  | { kind: "answered"; answered: AnsweredAsk }
  | { kind: "ask"; ask: InboxRow }
  | { kind: "thread"; thread: MyReplyRow };

/** The row's identity, and exactly what `?item=` carries: an ask by its own id, an answered ask
 *  by its ask's, a thread by its kind and its thread id, so an ask and a thread can never collide
 *  in the address. A thread's is its kind whatever type it is drawn as, which is the id the
 *  dismiss route names it by (`INBOX_DISMISS_ROW_PREFIXES`). */
export function rowId(row: InboxListRow): string {
  if (row.kind === "ask") return row.ask.id;
  if (row.kind === "answered") return row.answered.id;
  return `${threadKind(row.thread)}:${row.thread.thread_id}`;
}

/** When the row last had something written in it: the thread's own reply, or the ask's newest
 *  reply, falling back to the asking itself where nobody has replied. The sort's tiebreak and
 *  `newest` itself read this. An answered ask's is the reader's newest answer or reply on it. */
export function rowLastActivityAt(row: InboxListRow): string {
  if (row.kind === "thread") return row.thread.reply.created_at;
  if (row.kind === "answered") return row.answered.entries[0].at;
  return row.ask.last_reply?.created_at ?? row.ask.created_at;
}

/** The owning issue's priority as the row shows it: the one the issue works at, with the issue
 *  it comes from where it inherits it (`issuePriority`), or none where there is none to show: a
 *  thread with no issue, an issue with no priority, and every Agent row. An answered ask's is its
 *  issue's, as the answers read carries it. */
export function rowPriority(row: InboxListRow): PriorityView {
  if (row.kind === "ask") return issuePriority(row.ask);
  if (row.kind === "answered") return issuePriority(row.answered.entries[0]);
  const thread = inboxThreadRow(row.thread);
  return issuePriority(thread.kind === "agent" ? { priority: null } : thread);
}

/** The ask's urgency. A thread has none at all - urgency is a property of a question - so the
 *  Urgency filter and grouping put every thread row under `none`. An answered ask's is its own,
 *  as the answers read carries it; a server older than that field answers none, and the row then
 *  reads the Inbox's own row's while the Inbox lists the ask. */
export function rowUrgency(row: InboxListRow): AskUrgency | null {
  if (row.kind === "answered") {
    const { urgency } = row.answered.entries[0];
    if (urgency !== undefined && urgency !== "") return askUrgency(urgency);
    const listed = row.answered.listed;
    return listed === undefined ? null : rowUrgency(listed);
  }
  return row.kind === "ask" ? askUrgency(row.ask.urgency) : null;
}

/** Who wrote what the row shows, as both layouts' rows draw it: the ask's author, the writer of
 *  the thread's newest reply, and null for an answered ask, which the reader wrote. */
export function rowAuthor(row: InboxListRow): Actor | null {
  if (row.kind === "ask") return row.ask.author;
  return row.kind === "thread" ? row.thread.reply.author : null;
}

/** The server-computed gate belongs only to an issue, never to a project document or agent. */
export function rowApprovalGate(row: InboxListRow): readonly ApprovalGateLine[] | undefined {
  if (row.kind === "ask") {
    return row.ask.issue_key === null ? undefined : row.ask.approval_gate;
  }
  if (row.kind === "answered") return undefined;
  const thread = row.thread;
  return thread.kind === "agent" || thread.issue === undefined ? undefined : thread.approval_gate;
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
export function askWaitingOnPerson(ask: { readonly waiting_on_person?: string }): string | null {
  const person = ask.waiting_on_person;
  return person === undefined || person === "" ? null : person;
}

/**
 * Who holds the row. An ask is held by the person it waits on (`askWaitingOnPerson`, the
 * server's own answer), a document ask included, which follows its explicit recipient or its
 * project's default. A thread is the reader's own - the route answers nobody else's -
 * so it is held by whoever is reading, which is why the viewer is an argument here rather than
 * something this module could look up: the Inbox has it already, and a helper that read it again
 * would be a second answer to the same question. An answered ask in Done counts as the reader's
 * own too, as a thread does, so the Assignee filter's default, "You", keeps every ask the reader
 * answered, whoever it waits on now (the panels design v5, 6.8): 6.3 keeps every such ask in Done
 * for good, and Answered by you listed it with no filter.
 */
export function rowAssignee(row: InboxListRow, viewer: string): string | null {
  if (row.kind === "thread" || row.kind === "answered") return viewer;
  return askWaitingOnPerson(row.ask);
}

/**
 * Every person the Assignee filter keeps the row for, `null` for nobody: who holds it
 * (`rowAssignee`), and for an answered ask the person it waits on as well, by the rule the
 * answers read shares with every read of an ask (`waiting_on_person`), since another person
 * picked in Assignee still narrows an answered ask by the person it waits on (the panels design
 * v5, 6.8). The filter keeps a row when any of them is picked, and the field's counts count a row
 * under each of them (`inAssigneeFilter`, `filterCounts`). This is the one place that rule
 * stands.
 */
export function rowAssignees(row: InboxListRow, viewer: string): readonly (string | null)[] {
  const holder = rowAssignee(row, viewer);
  if (row.kind !== "answered") return [holder];
  const waitsOn = askWaitingOnPerson(row.answered.entries[0]);
  return waitsOn === holder ? [holder] : [holder, waitsOn];
}

/** What type of row this is, as the Type filter, the Type grouping and the row's own icon name
 *  it (`INBOX_THREAD_TYPES`): the type of the item the row starts from. An ask is a decision when
 *  it was written as a document's typed block, an approval when it is a document review, and a
 *  question otherwise - today's `askKind` rule, which named the row's badge before it named its
 *  icon. A thread takes the type of the item it starts from (`threadType`): an ask's thread its
 *  ask's, else a comment thread, an issue message thread or a message the reader sent an agent
 *  session. An answered ask is read off the kind and the block its answers name, by the ask's
 *  rule. */
export function rowType(row: InboxListRow): InboxThreadType {
  if (row.kind === "thread") return threadType(row.thread);
  if (row.kind === "answered") {
    const [newest] = row.answered.entries;
    if (newest.ask_kind === "approval") return "approval";
    return newest.block_id === undefined ? "question" : "decision";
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

/** The issue or project document a thread belongs to, or null for an Agent row, which belongs
 *  to neither: its thread is a message the reader sent a session. */
export function threadOwner(thread: MyReplyRow): OpenAskOwner | null {
  if (thread.kind === "agent") return null;
  if (thread.issue !== undefined) return { issue: thread.issue };
  return thread.document === undefined ? null : { document: thread.document };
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
