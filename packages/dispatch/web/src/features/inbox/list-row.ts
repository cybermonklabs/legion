import type {
  ApprovalGateLine,
  Artifact,
  Ask,
  AskUrgency,
  InboxRow,
  InboxThreadKind,
  MyAnswerRow,
  MyReplyRow,
  OpenAskOwner,
} from "@legion/contracts";
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";

import { rowLabelsOf } from "../../api/inbox-one-read";
import { askUrgency } from "../../components/list/urgency-words";
import { issueProject } from "../../lib/issue-key";
import { issuePriority, type PriorityView } from "../issue/issue-priority";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import {
  askInDocument,
  commentInDocument,
  type DispatchReferenceRoute,
  documentAddress,
  type InboxRowType,
} from "../refs/routes";
import { isDecisionAsk } from "./ask-decision";
import { askIssueKey } from "./ask-name";

export interface AnsweredAsk {
  readonly entries: readonly [MyAnswerRow, ...MyAnswerRow[]];
  readonly handledAt: string;
  readonly id: string;
  readonly keptAt: string | undefined;
  readonly thread: MyReplyRow | undefined;
}

export type InboxListRow =
  | { kind: "answered"; answered: AnsweredAsk }
  | { kind: "ask"; ask: InboxRow }
  | { kind: "thread"; thread: MyReplyRow };

function threadRowId(thread: MyReplyRow): string {
  return `${threadKind(thread)}:${thread.thread_id}`;
}

export function rowId(row: InboxListRow): string {
  if (row.kind === "ask") return row.ask.id;
  if (row.kind === "answered") {
    const { thread } = row.answered;
    return thread === undefined ? row.answered.id : threadRowId(thread);
  }
  return threadRowId(row.thread);
}

export function rowLastActivityAt(row: InboxListRow): string {
  if (row.kind === "thread") return row.thread.reply.created_at;
  if (row.kind === "answered") return row.answered.handledAt;
  return row.ask.last_reply?.created_at ?? row.ask.created_at;
}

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

export function rowStatus(row: InboxListRow): string | undefined {
  if (row.kind === "ask") return row.ask.issue?.status;
  const listed = row.kind === "answered" ? row.answered.thread : row.thread;
  if (listed === undefined) return undefined;
  const thread = inboxThreadRow(listed);
  return thread.kind === "agent" ? undefined : thread.issue_status;
}

export function rowUrgency(row: InboxListRow): AskUrgency | null {
  return row.kind === "ask" ? askUrgency(row.ask.urgency) : null;
}

export function rowApprovalGate(row: InboxListRow): readonly ApprovalGateLine[] | undefined {
  if (row.kind === "ask") {
    return row.ask.issue_key === null ? undefined : row.ask.approval_gate;
  }
  const thread = row.kind === "answered" ? row.answered.thread : row.thread;
  return thread === undefined || thread.kind === "agent" || thread.issue === undefined
    ? undefined
    : thread.approval_gate;
}

/** The approval lines a thread's row and its pane draw: none on a check-in thread whose approval
 *  nobody asked for, which says nothing of how its issue stands. */
export function drawnThreadGate(thread: MyReplyRow): readonly ApprovalGateLine[] | undefined {
  const gate = rowApprovalGate({ kind: "thread", thread });
  const checkIn = thread.check_in !== undefined && thread.kind === "comment";
  const unasked = gate?.every((line) => (line.approval?.state ?? "draft") === "draft") === true;
  return checkIn && unasked ? undefined : gate;
}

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

export function rowIssueKey(row: InboxListRow): string | undefined {
  if (row.kind === "ask") return askIssueKey(row.ask) ?? undefined;
  if (row.kind === "answered") return row.answered.entries[0].owner.issue?.key;
  const thread = inboxThreadRow(row.thread);
  return thread.kind === "agent" ? undefined : thread.issue?.key;
}

export function rowLabels(row: InboxListRow): readonly string[] | undefined {
  if (row.kind === "answered") return undefined;
  return rowLabelsOf(row.kind === "ask" ? row.ask : row.thread);
}

export function askProject(ask: InboxRow): string | null {
  const issue = askIssueKey(ask);
  if (issue !== null) return issueProject(issue);
  return ask.document?.project ?? null;
}

export function askWaitingOnPerson(ask: Ask): string | null {
  const person = ask.waiting_on_person;
  return person === undefined || person === "" ? null : person;
}

export function rowAssignee(row: InboxListRow, viewer: string): string | null {
  return row.kind === "ask" ? askWaitingOnPerson(row.ask) : viewer;
}

export function answeredWaitingOn(answered: AnsweredAsk): string | null {
  const person = answered.entries[0].waiting_on_person;
  return person === undefined || person === "" ? null : person;
}

export function rowType(row: InboxListRow): InboxRowType {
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

export function threadType(thread: MyReplyRow): InboxRowType {
  const row = inboxThreadRow(thread);
  if (row.kind === "agent") return "agent";
  if (row.kind === "ask") return row.ask_type ?? "question";
  return thread.check_in === undefined ? "comment" : "check-in";
}

export function threadKind(thread: MyReplyRow): InboxThreadKind {
  return thread.kind === "agent" ? "agent" : "reply";
}

const owners = new Map<string, OpenAskOwner>();

export function threadOwner(thread: MyReplyRow): OpenAskOwner | null {
  if (thread.kind === "agent") return null;
  const { document, issue } = thread;
  if (issue !== undefined) return keptOwner(`issue ${JSON.stringify(issue)}`, { issue });
  if (document === undefined) return null;
  return keptOwner(`document ${JSON.stringify(document)}`, { document });
}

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

export function askPagePath(ask: InboxRow): string | undefined {
  if (ask.document !== undefined) {
    const { project, slug } = ask.document;
    return buildProjectPath({ item: { id: ask.id, kind: "ask" }, kind: "document", project, slug });
  }
  const key = askIssueKey(ask);
  return key === null ? undefined : buildIssuePath({ id: ask.id, key, kind: "ask" });
}

export function rowDocumentAddress(
  row: InboxListRow | undefined,
  artifacts: readonly Artifact[] | null | undefined
): string | undefined {
  if (row?.kind === "ask") {
    const item = askInDocument(row.ask);
    return item === undefined
      ? undefined
      : (documentAddress(item, artifacts) ?? askPagePath(row.ask));
  }
  if (row?.kind !== "thread") return undefined;
  const thread = inboxThreadRow(row.thread);
  const item =
    thread.kind === "comment"
      ? commentInDocument({ anchor: thread.anchor, id: thread.thread_id })
      : undefined;
  return item === undefined ? undefined : (documentAddress(item, artifacts) ?? thread.ref);
}

export function isInboxRow<Row extends { readonly kind: string }>(
  row: Row
): row is Row & InboxListRow {
  return row.kind === "answered" || row.kind === "ask" || row.kind === "thread";
}

export function inboxRowOf(row: { readonly kind: string } | undefined): InboxListRow | undefined {
  return row !== undefined && isInboxRow(row) ? row : undefined;
}
