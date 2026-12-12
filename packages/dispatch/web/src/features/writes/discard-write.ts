import { clearAnswerQuestionBack } from "../inbox/answer-drafts";
import { clarificationOf } from "../inbox/clarification-write";
import type { Write, Writes } from "./write-store";

/** Discards a write and, for a question back, releases only its matching answer-draft hold. The
 * sign-in page can do this before the draft's owner signs back in. Answers whether the write was
 * discarded, so a caller can hand the focus on only after a discard that took place. */
export function discardWrite(writes: Writes, row: Write): boolean {
  const body = writes.requestOf(row.id)?.body;
  if (!writes.discard(row.id)) return false;
  const sent = clarificationOf(row, body);
  if (sent !== undefined) clearAnswerQuestionBack(sent.askId, sent.words, row.login);
  return true;
}
