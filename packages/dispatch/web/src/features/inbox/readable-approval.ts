import { QueryClientContext } from "@tanstack/react-query";
import { createContext, useContext } from "react";

import { approvalDocumentReadKeys } from "../../api/other-reads";
import { useRefusedReads } from "../../api/page-error";
import { refusedIssueDocuments } from "../../api/query-client";
import type { Ask, AskApprovalDocument } from "../../api/types";
import { approvalDocuments } from "../doc/form-refusals";
import { DOCUMENT_UNREADABLE } from "../doc/review-write";
import { askDocumentReadKeys, type RefusedReads } from "./list-row";
import { APPROVAL_REQUEST_WORDS } from "./request-approval-write";

export const InboxRefusedReads = createContext<RefusedReads | undefined>(undefined);

function approvalSentence(names: readonly string[]): string {
  const last = names.at(-1);
  return `Approve ${names.length > 1 ? `${names.slice(0, -1).join(", ")} and ` : ""}${last}?`;
}

function escapeName(name: string): string {
  return name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function redactedLegacyApproval(
  question: string,
  names: readonly string[],
  refused: readonly boolean[],
  retired: readonly string[]
): string | undefined {
  if (retired.length === 0 || !question.startsWith("Approve ")) return undefined;
  const hidden = new Set([...retired, ...names.filter((_, index) => refused[index])]);
  const titles = [...new Set([...names, ...retired])]
    .sort((first, second) => second.length - first.length)
    .map(escapeName)
    .join("|");
  const part = new RegExp(`(${titles}) \\(version [0-9]+\\)(, | and |\\?(?= |$))`, "y");
  part.lastIndex = "Approve ".length;
  const generated: string[] = [];
  const readable: string[] = [];
  let changed = false;
  for (let match = part.exec(question); match !== null; match = part.exec(question)) {
    const [, name = "", separator = ""] = match;
    const words = match[0].slice(0, -separator.length);
    const hide = hidden.has(name);
    generated.push(words);
    readable.push(hide ? "a document" : words);
    changed ||= hide;
    if (separator !== "?") continue;
    if (!changed || approvalSentence(generated) !== question.slice(0, part.lastIndex)) {
      return undefined;
    }
    return approvalSentence(readable) + question.slice(part.lastIndex);
  }
  return undefined;
}

function redactedApproval(
  question: string,
  documents: readonly AskApprovalDocument[],
  documentRefused: (document: AskApprovalDocument) => boolean,
  retired: readonly string[] = []
): string | undefined {
  const refused = documents.map(documentRefused);
  const hasCurrentRefusal = refused.some(Boolean);
  if (!hasCurrentRefusal && retired.length === 0) return undefined;

  const names = documents.map(({ name }) => escapeName(name));
  for (let count = documents.length; count > 0; count--) {
    const parts = names.slice(0, count).map((name) => `(${name} \\(version [0-9]+\\))`);
    const pattern = new RegExp(`^${approvalSentence(parts).slice(0, -1)}\\?(?= |$)`);
    const prefix = pattern.exec(question);
    if (prefix === null) continue;
    if (!refused.slice(0, count).some(Boolean)) return undefined;
    const readable = prefix.slice(1).map((name, index) => (refused[index] ? "a document" : name));
    return approvalSentence(readable) + question.slice(prefix[0].length);
  }
  return (
    redactedLegacyApproval(
      question,
      documents.map(({ name }) => name),
      refused,
      retired
    ) ?? (hasCurrentRefusal ? "Approval request" : undefined)
  );
}

export function redactedApprovalQuestion(
  ask: Ask,
  refused: RefusedReads,
  question = ask.question
): string | undefined {
  return ask.kind === "approval"
    ? redactedApproval(question, approvalDocuments(ask.approval), (document) =>
        refused(askDocumentReadKeys(ask, document.artifact_id))
      )
    : undefined;
}

export function useRedactedApprovalEditQuestion(ask: Ask) {
  const client = useContext(QueryClientContext);
  const refused = useRefusedReads();
  const current = approvalDocuments(ask.approval);
  const retired: string[] = [];
  if (client !== undefined && ask.kind === "approval" && ask.issue_key !== null) {
    for (const [id, name] of refusedIssueDocuments(client, ask.issue_key)) {
      if (!current.some((document) => document.artifact_id === id || document.name === name)) {
        retired.push(name);
      }
    }
  }
  return (question: string) =>
    ask.kind === "approval"
      ? redactedApproval(
          question,
          current,
          (document) => refused(askDocumentReadKeys(ask, document.artifact_id)),
          retired
        )
      : undefined;
}

export function approvalLeadRefused(ask: Ask, refused: RefusedReads): boolean {
  const lead = ask.approval?.artifact_id;
  return ask.kind === "approval" && lead !== undefined && refused(askDocumentReadKeys(ask, lead));
}

export function approvalAnswerRefusal(ask: Ask, refused: RefusedReads): string | null {
  if (ask.kind !== "approval") return null;
  if (approvalLeadRefused(ask, refused)) return DOCUMENT_UNREADABLE;
  return approvalDocuments(ask.approval).some(({ artifact_id }) =>
    refused(askDocumentReadKeys(ask, artifact_id))
  )
    ? APPROVAL_REQUEST_WORDS.unreadable_other
    : null;
}

export function redactedHistoryQuestion(
  question: string,
  documents: readonly AskApprovalDocument[] | undefined,
  refused: RefusedReads | undefined
): string | undefined {
  return documents === undefined || refused === undefined
    ? undefined
    : redactedApproval(question, documents, (document) =>
        refused(approvalDocumentReadKeys(document))
      );
}

export function useRedactedHistoryQuestion(
  question: string,
  documents: readonly AskApprovalDocument[] | undefined
): string | undefined {
  return redactedHistoryQuestion(question, documents, useContext(InboxRefusedReads));
}

export function useRedactedApprovalQuestion(ask: Ask): string | undefined {
  const refused = useContext(InboxRefusedReads);
  return refused === undefined ? undefined : redactedApprovalQuestion(ask, refused);
}
