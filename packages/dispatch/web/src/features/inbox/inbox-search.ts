import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";

import type { InboxRow, MyReplyRow } from "../../api/types";
import { askIssueKey } from "./ask-name";
import type { AnsweredAsk, InboxListRow } from "./list-row";

function inboxSearchHaystack(ask: InboxRow): string {
  const issueKey = askIssueKey(ask);
  const parts: (string | null | undefined)[] = [issueKey, ask.issue?.title];
  if (issueKey === null) {
    parts.push(ask.document?.name);
  }
  parts.push(ask.question, ask.author.id);
  if (ask.author.kind === "session") {
    parts.push(ask.author.origin?.session_title, ask.author.owner);
  }
  return parts.filter(Boolean).join(" ").toLowerCase();
}

function threadSearchHaystack(thread: MyReplyRow): string {
  const parts: (string | null | undefined)[] = [];
  const row = inboxThreadRow(thread);
  if (row.kind === "agent") {
    parts.push(row.session.id, row.session.name);
  } else {
    parts.push(row.issue?.key, row.issue?.title);
    if (row.issue === undefined) parts.push(row.document?.name);
  }
  const author = thread.reply.author;
  parts.push(thread.subject, author.id);
  if (author.kind === "session") {
    parts.push(author.origin?.session_title, author.owner);
  }
  return parts.filter(Boolean).join(" ").toLowerCase();
}

function answeredSearchHaystack(answered: AnsweredAsk): string {
  const [newest] = answered.entries;
  const parts: (string | null | undefined)[] = [newest.owner.issue?.key, newest.owner.issue?.title];
  if (newest.owner.issue === undefined) parts.push(newest.owner.document?.name);
  parts.push(newest.question);
  for (const entry of answered.entries) {
    if (entry.kind === "reply") parts.push(entry.reply.body);
    else parts.push(...(entry.answer.selected ?? []), entry.answer.text);
  }
  return parts.filter(Boolean).join(" ").toLowerCase();
}

export function matchesInboxSearch(row: InboxListRow, words: readonly string[]): boolean {
  if (words.length === 0) return true;
  const haystack =
    row.kind === "ask"
      ? inboxSearchHaystack(row.ask)
      : row.kind === "answered"
        ? answeredSearchHaystack(row.answered)
        : threadSearchHaystack(row.thread);
  return words.every((word) => haystack.includes(word));
}
