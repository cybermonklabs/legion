import { onDiscardByReader } from "../writes/discard-write";
import type { Write } from "../writes/write-rows";
import { watchWriteStores } from "../writes/write-store";
import { clearAnswerDraft, clearAnswerQuestionBack } from "./answer-drafts";

export function clarificationSubject(askId: string): string {
  return `clarification:${askId}`;
}

export function keptClarificationText(body: unknown): string | undefined {
  if (typeof body !== "object" || body === null) return undefined;
  const { body: text } = body as { readonly body?: unknown };
  return typeof text === "string" ? text : undefined;
}

function clarificationOf(row: Write, body: unknown): { askId: string; words: string } | undefined {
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

export const clarificationWatch = watchWriteStores({
  name: "clarification",
  opened: (writes) => {
    writes.onOutcome((outcome) => {
      if (outcome.kind !== "landed") return;
      const sent = clarificationOf(outcome.write, outcome.request?.body);
      if (sent === undefined) return;
      clearAnswerQuestionBack(sent.askId, sent.words, outcome.write.login);
      clearAnswerDraft(sent.askId, sent.words, outcome.write.login);
    });
  },
});

onDiscardByReader((row, request) => {
  const sent = clarificationOf(row, request?.body);
  if (sent !== undefined) clearAnswerQuestionBack(sent.askId, sent.words, row.login);
});
