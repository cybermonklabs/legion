import { spyOn } from "bun:test";

import { api } from "../api/client";
import { answerAskNames, askNameMember } from "./names-read";

/** The ask a `#q2` names in the rows that answer it here, and the question that ask asks. */
export const NAMED_ASK_ID = "2a7f1c90-1f4e-4a2b-9c3d-5e6f70819a2b";
export const NAMED_ASK = `dispatch://CORE-1/ask/${NAMED_ASK_ID}`;
export const NAMED_QUESTION = "Ship it?";

/**
 * Answers the reads a `#q2` is named through, for the text of one record alone: that record's
 * text is bound to the document `the-document`, whose map declares the ask above as `q2`, and the
 * page's names read says what the ask asks (`names-read.ts`). A text reads the map of its source
 * and then the map of the document that read names (`useQuestionMap`), so the two answer the same
 * map. Every other record's text is bound to `another-document`, whose map declares nothing, so a
 * mount that hands its construct the wrong record, or none, leaves `#q2` as the words written -
 * which is what each row that uses this tells apart.
 */
export function answerQuestionOf(kind: string, id: string): { restore(): void } {
  const questions = spyOn(api, "getReferenceQuestions").mockImplementation(
    async (asked, askedId) =>
      (asked === kind && askedId === id) || (asked === "artifact" && askedId === "the-document")
        ? {
            document: "the-document",
            questions: [{ ask: NAMED_ASK_ID, block_id: "q2", reference: NAMED_ASK }],
          }
        : { document: "another-document", questions: [] }
  );
  const ask = answerAskNames((ref) =>
    ref === NAMED_ASK ? askNameMember(ref, NAMED_QUESTION) : undefined
  );
  return {
    restore: () => {
      questions.mockRestore();
      ask.mockRestore();
    },
  };
}
