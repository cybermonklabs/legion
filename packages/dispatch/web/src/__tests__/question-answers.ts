import { spyOn } from "bun:test";

import { api } from "../api/client";
import { askRow, askWithThread, questionsRead } from "../features/refs/reference-fixture";

/** The ask a `#q2` names in the rows that answer it here, and the question that ask asks. */
export const NAMED_ASK_ID = "2a7f1c90-1f4e-4a2b-9c3d-5e6f70819a2b";
export const NAMED_ASK = `dispatch://CORE-1/ask/${NAMED_ASK_ID}`;
export const NAMED_QUESTION = "Ship it?";

/** The ask as a question map's row and its own read carry it: the question block `q2` of the
 *  document, settled into the ask `NAMED_ASK` names. */
const namedAsk = askRow({
  author: { id: "planner", kind: "session" },
  block_id: "q2",
  created_at: "2026-01-01T00:00:00Z",
  id: NAMED_ASK_ID,
  question: NAMED_QUESTION,
  question_block_id: "q2",
  ref: NAMED_ASK,
});

/**
 * Answers the reads a `#q2` is named through, for the text of one record alone: that record's
 * text is bound to the document `the-document`, whose map declares the ask above as `q2`, and the
 * ask's own read says what it asks. A text reads the map of its source and then the map of the
 * document that read names (`useQuestionMap`), so the two answer the same map. Every other
 * record's text is bound to `another-document`, whose map declares nothing, so a mount that hands
 * its construct the wrong record, or none, leaves `#q2` as the words written - which is what each
 * row that uses this tells apart.
 */
export function answerQuestionOf(kind: string, id: string): { restore(): void } {
  const questions = spyOn(api, "getReferenceQuestions").mockImplementation(
    async (asked, askedId) =>
      (asked === kind && askedId === id) || (asked === "artifact" && askedId === "the-document")
        ? questionsRead([namedAsk], "the-document")
        : questionsRead([], "another-document")
  );
  const ask = spyOn(api, "getAsk").mockResolvedValue(askWithThread(namedAsk));
  return {
    restore: () => {
      questions.mockRestore();
      ask.mockRestore();
    },
  };
}
