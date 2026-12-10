import { clearAnswerQuestionBack } from "../inbox/answer-drafts";
import type { Write, Writes } from "./write-store";

/** Discards a write and, for a question back, releases only its matching answer-draft hold. The
 * sign-in page can do this before the draft's owner signs back in. */
export function discardWrite(writes: Writes, row: Write): void {
  const body = writes.requestOf(row.id)?.body;
  if (!writes.discard(row.id)) return;
  if (typeof body !== "object" || body === null) return;
  const { ask_id: askId, body: words } = body as { ask_id?: unknown; body?: unknown };
  if (
    typeof askId === "string" &&
    typeof words === "string" &&
    row.subject === `clarification:${askId}`
  ) {
    clearAnswerQuestionBack(askId, words, row.login);
  }
}
