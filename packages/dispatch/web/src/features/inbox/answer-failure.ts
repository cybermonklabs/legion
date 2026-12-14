import { ApiError, apiErrorMessage, type WriteMethod } from "../../api/client";
import {
  ASK_ANSWER_FAILURE_WORDS,
  ASK_FORM_WORDS,
  askAnswerFormRefusal,
} from "../ask-body/ask-body-words";
import { stoppedNote } from "../writes/useKeyedWrite";

/** What the card says of an answer or a question back that failed, and how it changes the box
 *  after a refusal of the form: pure, so the answer form (`useAskAnswerForm`), the Inbox's short
 *  row (`AskShortRow`) and the ask body read the same words. */

/** A failed answer, as the card shows it. */
export interface AskAnswerFailure {
  message: string;
  /** False for a refusal the same answer never gets past. */
  retryable: boolean;
  /** False for a refusal Pending changes speaks as its row's alert, which the card then says as
   *  plain text: a kept answer's Retry refused under the Inbox's hold. */
  alert?: boolean;
}

/**
 * The answer field after a refusal of the form: Dispatch's reason for the author, then one empty
 * line and the note that the person typed, as it was. A field that holds no note takes the reason
 * alone, and one that already starts with the reason keeps its text.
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
 * card has already picked, so the card names the press that is left (`askAnswerFormRefusal`).
 * An answer the reader stopped may have been saved, and the card's Retry makes that very press
 * again (`retryLast`). Any other failure may pass on a retry. The Inbox's short row says the same
 * words of a refused answer (`AskShortRow`).
 */
export function answerFailure(answer: {
  readonly error: Error;
  readonly method: WriteMethod | undefined;
}): AskAnswerFailure {
  const stopped = stoppedNote(
    answer,
    ASK_FORM_WORDS.stopped.answer,
    ASK_FORM_WORDS.stopped.answer_done
  );
  if (stopped !== undefined) {
    return { message: stopped, retryable: true };
  }
  const { error } = answer;
  if (error instanceof ApiError) {
    switch (error.code) {
      case "ASK_ANSWER_CHANGED":
        return {
          message: ASK_ANSWER_FAILURE_WORDS.changed,
          retryable: false,
        };
      case "NOT_ANSWERER":
        return {
          message: ASK_ANSWER_FAILURE_WORDS.notAnswerer,
          retryable: false,
        };
      case "ASK_APPROVAL_REVIEW":
        return {
          message: ASK_ANSWER_FAILURE_WORDS.approvalReview,
          retryable: false,
        };
      case "ASK_CLOSED":
        return {
          message: ASK_ANSWER_FAILURE_WORDS.closed,
          retryable: false,
        };
      case "ASK_RESOLVED":
        return { message: ASK_ANSWER_FAILURE_WORDS.resolved, retryable: false };
      case "ASK_EDITED":
        return {
          message: ASK_ANSWER_FAILURE_WORDS.edited,
          retryable: false,
        };
      case "CAP_EXCEEDED":
        return {
          message: apiErrorMessage(error, ASK_ANSWER_FAILURE_WORDS.documentTooLarge),
          retryable: false,
        };
      case "SPEC_FORM":
        // Dispatch sends `refusal` in every SPEC_FORM body (the OpenAPI document requires it).
        return { message: askAnswerFormRefusal(error.refusal), retryable: false };
    }
  }
  return { message: ASK_ANSWER_FAILURE_WORDS.failed, retryable: true };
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
