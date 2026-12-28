import { clearAnswerQuestionBack } from "../inbox/answer-drafts";
import { clarificationOf } from "../inbox/clarification-write";
import type { Write, Writes } from "./write-store";

export function discardWrite(writes: Writes, row: Write): boolean {
  const body = writes.requestOf(row.id)?.body;
  if (!writes.discard(row.id)) return false;
  const sent = clarificationOf(row, body);
  if (sent !== undefined) clearAnswerQuestionBack(sent.askId, sent.words, row.login);
  return true;
}
