import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";

import type { InboxRow, MyReplyRow } from "../../api/types";
import { askIssueKey } from "./ask-name";
import type { AnsweredAsk, InboxListRow, RefusedReads } from "./list-row";
import { redactedApprovalQuestion, redactedHistoryQuestion } from "./readable-approval";

function inboxSearchHaystack(ask: InboxRow, refused: RefusedReads | undefined): string {
  const issueKey = askIssueKey(ask);
  const parts: (string | null | undefined)[] = [issueKey, ask.issue?.title];
  if (issueKey === null) {
    parts.push(ask.document?.name);
  }
  const redacted = refused === undefined ? undefined : redactedApprovalQuestion(ask, refused);
  parts.push(redacted ?? ask.question, ask.author.id);
  if (ask.author.kind === "session") {
    parts.push(ask.author.origin?.session_title, ask.author.owner);
  }
  return parts.filter(Boolean).join(" ").toLowerCase();
}

function threadSearchHaystack(thread: MyReplyRow, refused: RefusedReads | undefined): string {
  const parts: (string | null | undefined)[] = [];
  const row = inboxThreadRow(thread);
  if (row.kind === "agent") {
    parts.push(row.session.id, row.session.name);
  } else {
    parts.push(row.issue?.key, row.issue?.title);
    if (row.issue === undefined) parts.push(row.document?.name);
  }
  const author = thread.reply.author;
  const subject = redactedHistoryQuestion(thread.subject, thread.approval_documents, refused);
  parts.push(subject ?? thread.subject, author.id);
  if (author.kind === "session") {
    parts.push(author.origin?.session_title, author.owner);
  }
  return parts.filter(Boolean).join(" ").toLowerCase();
}

function answeredSearchHaystack(answered: AnsweredAsk, refused: RefusedReads | undefined): string {
  const [newest] = answered.entries;
  const parts: (string | null | undefined)[] = [newest.owner.issue?.key, newest.owner.issue?.title];
  if (newest.owner.issue === undefined) parts.push(newest.owner.document?.name);
  const question = redactedHistoryQuestion(newest.question, newest.approval_documents, refused);
  parts.push(question ?? newest.question);
  for (const entry of answered.entries) {
    parts.push(...(entry.answer?.selected ?? []), entry.answer?.text, entry.reply?.body);
  }
  return parts.filter(Boolean).join(" ").toLowerCase();
}

export function matchesInboxSearch(
  row: InboxListRow,
  words: readonly string[],
  refused?: RefusedReads
): boolean {
  if (words.length === 0) return true;
  const haystack =
    row.kind === "ask"
      ? inboxSearchHaystack(row.ask, refused)
      : row.kind === "answered"
        ? answeredSearchHaystack(row.answered, refused)
        : threadSearchHaystack(row.thread, refused);
  return words.every((word) => haystack.includes(word));
}
