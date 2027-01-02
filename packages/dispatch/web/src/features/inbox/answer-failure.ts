import {
  ApiError,
  apiErrorCodeIn,
  apiErrorMessage,
  isCapExceeded,
  isSpecFormRefusal,
  type WriteMethod,
} from "../../api/client";
import type { AnswerTakeBackKind } from "../ask-body/answer-change";
import { ASK_APPROVAL_WORDS, ASK_FORM_WORDS, ASK_RECORD_WORDS } from "../ask-body/ask-body-words";
import {
  endedWithoutVerdict,
  stoppedNote,
  type WriteFailure,
  writeFailure,
} from "../writes/keyed-write";
import { type KeptEnding, keptNote } from "../writes/useKeyedWrite";

const HELD_BY_THE_CARD: ReadonlySet<string> = new Set(["ASK_RESOLVED"]);

export const QUESTION_CHANGED = "Your answer was not saved, because the question changed.";

function cardFormNextStep(send: string): string {
  return `To send these findings to the author, choose ${send}.`;
}

export function withRefusalReason(reason: string, note: string): string {
  if (note.startsWith(reason)) return note;
  return note.trim() === "" ? reason : `${reason}\n\n${note}`;
}

function cardReason(error: Error): string | undefined {
  if (!(error instanceof ApiError)) return undefined;
  const doubted = endedWithoutVerdict(error);
  const tried = doubted ? "the last try" : "your answer";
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
      return doubted
        ? "The last try was not saved, because the question changed."
        : QUESTION_CHANGED;
    default:
      return undefined;
  }
}

function dispatchReason(
  error: Error,
  asksChanges: boolean,
  findingsSend: string
): string | undefined {
  if (isSpecFormRefusal(error)) {
    if (error.refusal === undefined) return error.message;
    return asksChanges ? `${error.refusal}\n${cardFormNextStep(findingsSend)}` : error.refusal;
  }
  if (!isCapExceeded(error)) return undefined;
  const tried = endedWithoutVerdict(error) ? "The last try" : "Your answer";
  return apiErrorMessage(
    error,
    `${tried} was not saved, because its document would be too large to load.`
  );
}

export function approvalFindingsFailure(error: Error, findingsSend: string): WriteFailure {
  const { approval, approval_done } = ASK_APPROVAL_WORDS;
  const reason = dispatchReason(error, true, findingsSend) ?? error.message;
  return writeFailure({ error, method: undefined }, approval, approval_done, reason, reason);
}

export function answerFailure(answer: {
  readonly asksChanges?: boolean;
  readonly closed?: boolean;
  readonly error: Error;
  readonly method: WriteMethod | undefined;
}): WriteFailure {
  const closed = answer.closed === true && endedWithoutVerdict(answer.error);
  const failure = writeFailure(
    answer,
    "your answer",
    "saved",
    apiErrorMessage(answer.error, "Could not save your answer."),
    cardReason(answer.error) ??
      dispatchReason(answer.error, answer.asksChanges ?? true, ASK_FORM_WORDS.answer) ??
      (closed ? ASK_FORM_WORDS.stopped.closed : undefined)
  );
  return apiErrorCodeIn(answer.error, HELD_BY_THE_CARD)
    ? { ...failure, retryable: false }
    : failure;
}

export function keptAnswerNote(kept: KeptEnding, closed = false): string {
  const { method, refusal } = kept;
  return (closed && endedWithoutVerdict(refusal)) || cardReason(refusal) !== undefined
    ? answerFailure({ closed, error: refusal, method }).message
    : keptNote(kept, ASK_FORM_WORDS.stopped.answer, ASK_FORM_WORDS.stopped.answer_done);
}

function takeBackReason(error: Error): string | undefined {
  if (!(error instanceof ApiError)) return undefined;
  switch (error.code) {
    case "NOT_ANSWERER":
      return "Only the person who answered can take back this answer.";
    case "ASK_RESOLVED":
      return "This ask was closed, so its answer stands.";
    case "ISSUE_CLOSED":
      return "This ask's issue is closed, so its answer stands.";
    default:
      return cardReason(error);
  }
}

export function takeBackFailure(
  takeBack: {
    readonly error: Error;
    readonly method: WriteMethod | undefined;
  },
  kind: AnswerTakeBackKind = "answer"
): WriteFailure {
  const { failed, what } = ASK_RECORD_WORDS.take_back[kind];
  return writeFailure(
    takeBack,
    what,
    ASK_RECORD_WORDS.stopped.done,
    apiErrorMessage(takeBack.error, failed),
    takeBackReason(takeBack.error)
  );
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
