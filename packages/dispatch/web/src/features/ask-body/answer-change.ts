import type { Ask, AskAnswer } from "@legion/contracts";
import { REQUEST_CHANGES } from "../inbox/ask-approval-answer";
import { isViewer } from "../refs/actor";
import type { ASK_RECORD_WORDS } from "./ask-body-words";

export type AnswerTakeBackKind = keyof typeof ASK_RECORD_WORDS.take_back;

/** Whether the viewer gave the ask's standing answer, so that they may take it back. */
export function mayTakeBackAnswer(
  ask: Pick<Ask, "answer" | "state">,
  viewer: string | undefined
): boolean {
  return (
    ask.state === "answered" &&
    ask.answer !== null &&
    isViewer({ id: ask.answer.user, kind: "user" }, viewer)
  );
}

export function mayChangeAnswer(
  ask: Pick<Ask, "answer" | "kind" | "state">,
  viewer: string | undefined
): boolean {
  return ask.kind !== "approval" && mayTakeBackAnswer(ask, viewer);
}

/** What a take-back takes back: an answer, or an approval request's Approve or Request changes. */
export function takeBackKind(
  ask: Partial<Pick<Ask, "kind">>,
  answer: Pick<AskAnswer, "selected"> | undefined
): AnswerTakeBackKind {
  if (ask.kind !== "approval") return "answer";
  return (answer?.selected ?? []).includes(REQUEST_CHANGES) ? "change_request" : "approval";
}
