import { ApiError, apiErrorMessage, type WriteMethod } from "../../api/client";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { stoppedNote } from "../writes/useKeyedWrite";

/** What the card says of an answer or a question back that failed, and how it changes the box
 *  after a refusal of the form: pure, so the answer form (`useAskAnswerForm`), the Inbox's short
 *  row (`AskShortRow`) and the ask body read the same words. */

/** A failed answer, as the card shows it. */
export interface AskAnswerFailure {
  message: string;
  /** False for a refusal the same answer never gets past. */
  retryable: boolean;
}

/** The next step of a form refusal on the card, once it has picked Request changes and filled the
 *  reason with what Dispatch wrote for the author. */
const CARD_FORM_NEXT_STEP = "To send these findings to the author, choose Answer.";

/**
 * The answer field after a refusal of the form (plan decision 14): Dispatch's reason for the
 * author, then one empty line and the note that the person typed, as it was. A field that holds no
 * note takes the reason alone, and one that already starts with the reason keeps its text.
 */
export function withRefusalReason(reason: string, note: string): string {
  if (note.startsWith(reason)) return note;
  return note.trim() === "" ? reason : `${reason}\n\n${note}`;
}

/**
 * The refusals the same answer is refused with again however often it is sent, and what the card
 * says for each: the ask was answered or closed elsewhere, its question changed (the card reloads
 * it, so the next answer is to the new wording), writing even its server state would leave the
 * document's live state past what the server can decode, or an approval of a document whose text
 * breaks the form of The Spec. For that one the card shows Dispatch's own words, which name each
 * text (`ApiError.refusal`), with its own next step: Dispatch's names Request changes, which the
 * card has already picked, so the card's names the press that is left (`CARD_FORM_NEXT_STEP`).
 * An answer the reader stopped may have been saved, and the card's Retry makes that very press
 * again (`retryLast`). Any other failure may pass on a retry. The Inbox's short row says the same
 * words of a refused answer (`AskShortRow`).
 */
export function answerFailure(answer: {
  readonly error: Error;
  readonly method: WriteMethod | undefined;
}): AskAnswerFailure {
  const stopped = stoppedNote(answer, "your answer", "saved");
  if (stopped !== undefined) {
    return { message: stopped, retryable: true };
  }
  const { error } = answer;
  if (error instanceof ApiError) {
    switch (error.code) {
      case "ASK_ANSWER_CHANGED":
        return {
          message: "The answer changed since you opened it; here is the current one.",
          retryable: false,
        };
      case "NOT_ANSWERER":
        return {
          message: "Only the person who answered can change this answer.",
          retryable: false,
        };
      case "ASK_APPROVAL_REVIEW":
        return {
          message: "An approval is a review; record a new review on the document.",
          retryable: false,
        };
      case "ASK_CLOSED":
        return {
          message: "This ask was already answered, so your answer was not saved.",
          retryable: false,
        };
      case "ASK_RESOLVED":
        return { message: "This ask was closed, so your answer was not saved.", retryable: false };
      case "ASK_EDITED":
        return {
          message: "Your answer was not saved, because the question changed.",
          retryable: false,
        };
      case "CAP_EXCEEDED":
        return {
          message: apiErrorMessage(
            error,
            "Your answer was not saved, because its document would be too large to load."
          ),
          retryable: false,
        };
      case "SPEC_FORM":
        // Dispatch sends `refusal` in every SPEC_FORM body (the OpenAPI document requires it).
        return { message: `${error.refusal}\n${CARD_FORM_NEXT_STEP}`, retryable: false };
    }
  }
  return { message: "Could not save your answer.", retryable: true };
}

/** What the card says of a question back the reader stopped, or that Dispatch refused: a stopped
 *  one may have been sent, and the card's Retry makes that very press again (`retryLast`). The
 *  Inbox's short row says the same words of it (`AskShortRow`). */
export function clarificationFailure(clarification: {
  readonly error: unknown;
  readonly method: WriteMethod | undefined;
}): string {
  return (
    stoppedNote(
      clarification,
      ASK_FORM_WORDS.stopped.clarification,
      ASK_FORM_WORDS.stopped.clarification_done
    ) ?? ASK_FORM_WORDS.clarification_failed
  );
}
