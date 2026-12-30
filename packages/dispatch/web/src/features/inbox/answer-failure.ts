import { ApiError, apiErrorCodeIn, apiErrorMessage, type WriteMethod } from "../../api/client";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import {
  endedWithoutVerdict,
  stoppedNote,
  type WriteFailure,
  writeFailure,
} from "../writes/keyed-write";
import { type KeptEnding, keptNote } from "../writes/useKeyedWrite";

const CARD_FORM_NEXT_STEP = "To send these findings to the author, choose Answer.";

export function withRefusalReason(reason: string, note: string): string {
  if (note.startsWith(reason)) return note;
  return note.trim() === "" ? reason : `${reason}\n\n${note}`;
}

function decidedReason(error: Error): string | undefined {
  if (!(error instanceof ApiError)) return undefined;
  const doubted = endedWithoutVerdict(error);
  const tried = doubted ? "the last try" : "your answer";
  const Tried = doubted ? "The last try" : "Your answer";
  switch (error.code) {
    case "ASK_ANSWER_CHANGED":
      return "The answer changed since you opened it; here is the current one.";
    case "NOT_ANSWERER":
      return "Only the person who answered can change this answer.";
    case "ASK_APPROVAL_REVIEW":
      return "An approval is a review; record a new review on the document.";
    case "ASK_CLOSED":
      return `This ask was already answered, so ${tried} was not saved.`;
    case "ASK_RESOLVED":
      return `This ask was closed, so ${tried} was not saved.`;
    case "ASK_EDITED":
      return `${Tried} was not saved, because the question changed.`;
    case "CAP_EXCEEDED":
      return apiErrorMessage(
        error,
        `${Tried} was not saved, because its document would be too large to load.`
      );
    case "SPEC_FORM":
      return `${error.refusal}\n${CARD_FORM_NEXT_STEP}`;
    default:
      return undefined;
  }
}

export function answerFailure(answer: {
  readonly closed?: boolean;
  readonly error: Error;
  readonly method: WriteMethod | undefined;
}): WriteFailure {
  const closed = answer.closed === true && endedWithoutVerdict(answer.error);
  return writeFailure(
    answer,
    "your answer",
    "saved",
    "Could not save your answer.",
    decidedReason(answer.error) ?? (closed ? ASK_FORM_WORDS.stopped.closed : undefined)
  );
}

const DISPATCH_WORDS = new Set(["CAP_EXCEEDED", "SPEC_FORM"]);

export function keptAnswerNote(kept: KeptEnding, closed = false): string {
  const { method, refusal } = kept;
  const ownWords =
    (closed && endedWithoutVerdict(refusal)) ||
    (decidedReason(refusal) !== undefined && !apiErrorCodeIn(refusal, DISPATCH_WORDS));
  return ownWords
    ? answerFailure({ closed, error: refusal, method }).message
    : keptNote(kept, ASK_FORM_WORDS.stopped.answer, ASK_FORM_WORDS.stopped.answer_done);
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
    ) ?? ASK_FORM_WORDS.clarification_failed
  );
}
