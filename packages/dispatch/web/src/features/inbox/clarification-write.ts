import type { Write, Writes } from "../writes/write-store";
import { clearAnswerDraft, clearAnswerQuestionBack } from "./answer-drafts";

/** The subject of a question back on an ask, used to take its kept write up again. */
export function clarificationSubject(askId: string): string {
  return `clarification:${askId}`;
}

/** The words of a kept question back, from the body of the request it was kept as. */
export function keptClarificationText(body: unknown): string | undefined {
  if (typeof body !== "object" || body === null) return undefined;
  const { body: text } = body as { readonly body?: unknown };
  return typeof text === "string" ? text : undefined;
}

/** A question back's ask and words, only where the request and its subject name the same ask. */
export function clarificationOf(
  row: Write,
  body: unknown
): { askId: string; words: string } | undefined {
  if (typeof body !== "object" || body === null) return undefined;
  const { ask_id: askId } = body as { readonly ask_id?: unknown };
  const words = keptClarificationText(body);
  if (
    typeof askId !== "string" ||
    words === undefined ||
    row.subject !== clarificationSubject(askId)
  ) {
    return undefined;
  }
  return { askId, words };
}

/** Every landed question back releases its matching draft, including one retried by the shell while
 * no card for the ask is drawn. The outcome carries the request even after its write is removed. */
export function watchClarificationLandings(writes: Writes): void {
  writes.onOutcome((outcome) => {
    if (outcome.kind !== "landed") return;
    const sent = clarificationOf(outcome.write, outcome.request?.body);
    if (sent === undefined) return;
    clearAnswerQuestionBack(sent.askId, sent.words, outcome.write.login);
    clearAnswerDraft(sent.askId, sent.words, outcome.write.login);
  });
}
