import { ApiError, apiErrorMessage, type WriteMethod } from "../../api/client";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { mayStandUnderItsKey, stoppedWriteNote } from "../writes/keyed-write";
import { stoppedNote } from "../writes/useKeyedWrite";

export interface AskAnswerFailure {
  message: string;
  retryable: boolean;
}

function cardFormNextStep(send: string): string {
  return `To send these findings to the author, choose ${send}.`;
}

export function withRefusalReason(reason: string, note: string): string {
  if (note.startsWith(reason)) return note;
  return note.trim() === "" ? reason : `${reason}\n\n${note}`;
}

export function answerFailure(
  answer: {
    readonly error: Error;
    readonly method: WriteMethod | undefined;
  },
  findingsSend: string = ASK_FORM_WORDS.answer
): AskAnswerFailure {
  const { answer: what, answer_done: made } = ASK_FORM_WORDS.stopped;
  const stopped = stoppedNote(answer, what, made);
  if (stopped !== undefined) {
    return { message: stopped, retryable: true };
  }
  const { error } = answer;
  if (mayStandUnderItsKey(error)) {
    return {
      message: stoppedWriteNote(what, made, { method: "PUT", stopped: error }),
      retryable: true,
    };
  }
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
      case "ASK_ANSWERED":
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
        return {
          message: `${error.refusal}\n${cardFormNextStep(findingsSend)}`,
          retryable: false,
        };
    }
  }
  return { message: apiErrorMessage(error, "Could not save your answer."), retryable: true };
}

export function clarificationFailure(clarification: {
  readonly error: unknown;
  readonly method: WriteMethod | undefined;
}): string {
  return (
    stoppedNote(
      clarification,
      ASK_FORM_WORDS.stopped.clarification,
      ASK_FORM_WORDS.stopped.clarification_done
    ) ?? apiErrorMessage(clarification.error, ASK_FORM_WORDS.clarification_failed)
  );
}
