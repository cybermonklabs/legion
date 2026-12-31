import type { InboxThreadKind } from "@legion/contracts";
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import type { QueryKey } from "@tanstack/react-query";

import { approvalDocumentReadKeys } from "../../api/other-reads";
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
import { askUrgency } from "../../components/list/urgency-words";
import { issueProject } from "../../lib/issue-key";
import { approvalDocuments } from "../doc/form-refusals";
import { issuePriority, type PriorityView } from "../issue/issue-priority";
import type { DispatchReferenceRoute } from "../refs/routes";
import { referenceReadKeys } from "../refs/target-id";
import { isDecisionAsk } from "./ask-decision";
import { askIssueKey } from "./ask-name";

export type RefusedReads = (keys: readonly QueryKey[]) => boolean;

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

export function threadType(thread: MyReplyRow): InboxThreadType {
  const row = inboxThreadRow(thread);
  if (row.kind === "agent") return "agent";
  if (row.kind === "ask") return row.ask_type ?? "question";
  return row.kind === "message" ? "message" : "comment";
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

type AskWithDocument = Ask & Partial<Pick<InboxRow, "document">>;

function askDocumentAddresses(
  ask: AskWithDocument,
  includeApprovalDocument = true
): { id: string | null | undefined; key: QueryKey }[] {
  const addresses: { id: string | null | undefined; key: QueryKey }[] = [];
  const issue = ask.issue_key;
  if (ask.document !== undefined) {
    addresses.push({
      id: ask.artifact_id,
      key: ["doc-summary", ask.document.project, ask.document.slug],
    });
  }
  if (issue !== null && ask.block_artifact !== undefined) {
    const { id, slug } = ask.block_artifact;
    addresses.push({ id, key: ["artifacts", issue, slug] });
  }
  for (const { document, id } of [
    { document: ask.anchor_artifact, id: ask.anchor?.artifact_id },
    ...(includeApprovalDocument
      ? [{ document: ask.approval_artifact, id: ask.approval?.artifact_id }]
      : []),
  ]) {
    if (document === undefined || id === undefined) continue;
    if (issue !== null) addresses.push({ id, key: ["artifacts", issue, document.slug] });
    else if (document.project !== "") {
      addresses.push({ id, key: ["doc-summary", document.project, document.slug] });
    }
  }
  return addresses;
}

export function askDocumentReadKeys(ask: AskWithDocument, id: string): QueryKey[] {
  const document = approvalDocuments(ask.approval).find(({ artifact_id }) => artifact_id === id);
  const reads: QueryKey[] =
    document === undefined ? [["artifact", id]] : approvalDocumentReadKeys(document);
  if (reads.length > 1) return reads;
  for (const candidate of askDocumentAddresses(ask)) {
    if (candidate.id === id) reads.push(candidate.key);
  }
  return reads;
}

export function readableApprovalGate(
  row: InboxListRow,
  refused: RefusedReads
): readonly ApprovalGateLine[] | undefined {
  return rowApprovalGate(row)?.filter(
    ({ artifact_id: id }) =>
      id === null ||
      !refused(row.kind === "ask" ? askDocumentReadKeys(row.ask, id) : [["artifact", id]])
  );
}

export function inboxRowReadKeys(
  row: InboxListRow,
  { includeApprovalDocument = true }: { readonly includeApprovalDocument?: boolean } = {}
): readonly QueryKey[] {
  switch (row.kind) {
    case "ask": {
      const { ask } = row;
      const issue = askIssueKey(ask);
      const reads: QueryKey[] = [["ask", ask.id]];
      if (issue !== null) reads.push(["issue", issue]);
      const approvalId = includeApprovalDocument ? ask.approval?.artifact_id : undefined;
      for (const { id, key } of askDocumentAddresses(ask, includeApprovalDocument)) {
        if (approvalId === undefined || id !== approvalId) reads.push(key);
      }
      if (approvalId !== undefined) reads.push(...askDocumentReadKeys(ask, approvalId));
      for (const id of [
        ask.artifact_id,
        ask.anchor?.artifact_id,
        ask.block_artifact?.id,
        ask.question_document,
      ]) {
        if (id != null) reads.push(["artifact", id]);
      }
      return reads;
    }
    case "thread": {
      const thread = inboxThreadRow(row.thread);
      if (thread.kind === "agent") {
        const keys = ["agents", thread.session.id, "messages"];
        return [keys, [...keys, "message", thread.thread_id]];
      }
      const reads = referenceReadKeys(threadReferenceRoute(thread));
      for (const id of [thread.anchor?.artifact_id, thread.question_document]) {
        if (id != null) reads.push(["artifact", id]);
      }
      return reads;
    }
    case "answered": {
      const reads = referenceReadKeys(answeredReferenceRoute(row.answered));
      const document = row.answered.entries[0].question_document;
      if (document != null) reads.push(["artifact", document]);
      return reads;
    }
  }
}
