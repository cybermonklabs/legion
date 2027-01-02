import { useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useRef } from "react";

import { api, takeBackAnswerRequest } from "../../api/client";
import { dispatchNow } from "../../api/dispatch-clock";
import { inboxThreadsKey } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { Ask, AskAnswer, AskRead } from "../../api/types";
import { armAcceptedHandOff, pressLive, pressOfWrite } from "../../components/focus-place";
import type { AnswerTakeBackControl } from "../ask-body/AskAnswerResult";
import { takeBackKind } from "../ask-body/answer-change";
import { ASK_RECORD_WORDS } from "../ask-body/ask-body-words";
import { useAskSubmitGuard } from "../writes/second-press";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { takeBackFailure } from "./answer-failure";
import { invalidateRequestReviewReads } from "./owner-reads";
import { threadWithAsk } from "./useAskThreadRead";
import { editedAfter } from "./version-hold";

interface TakeBackPress {
  readonly answer: AskAnswer;
  readonly ask: Ask;
  readonly keepsFocus: () => boolean;
}

export function takeBackSubject(askId: string): string {
  return `take-back:${askId}`;
}

export function answerTakenBack(
  answer: AskAnswer | null,
  answers: readonly AskAnswer[],
  takenBackAt?: string
): boolean {
  if (answer === null) return false;
  if (answer.at === takenBackAt) return true;
  return answers.some((entry) => entry.at === answer.at && entry.withdrawn_at != null);
}

function takenBackAt(body: unknown): string | undefined {
  if (typeof body !== "object" || body === null || !("expected_answer_at" in body)) {
    return undefined;
  }
  const at = body.expected_answer_at;
  return typeof at === "string" ? at : undefined;
}

export function useTakeBackAnswer({
  answer,
  answers,
  ask,
  onTakenBack,
}: {
  readonly answer: AskAnswer | null;
  readonly answers: readonly AskAnswer[];
  readonly ask: Ask;
  readonly onTakenBack: (press: TakeBackPress, focus: boolean, taken: AskAnswer) => void;
}): {
  control: AnswerTakeBackControl | undefined;
  failure: string | null;
  pending: boolean;
} {
  const queryClient = useQueryClient();
  const submitGuard = useAskSubmitGuard(ask.id);
  const pressed = useRef(false);
  const restored = useRef<TakeBackPress | undefined>(undefined);
  const restore = (press: TakeBackPress, focus: boolean, taken: AskAnswer) => {
    if (restored.current === press) return;
    restored.current = press;
    onTakenBack(press, focus, taken);
    void queryClient.invalidateQueries({ queryKey: ["me", "answers"] });
    void queryClient.invalidateQueries({ queryKey: inboxThreadsKey });
    invalidateRequestReviewReads(queryClient, press.ask);
  };
  const landed = (reopened: Ask | null, press: TakeBackPress) => {
    const { id } = press.ask;
    const focus = press.keepsFocus();
    if (reopened !== null) {
      const withdrawnAt = new Date(dispatchNow() ?? Date.now()).toISOString();
      const takenFrom = (answers: readonly AskAnswer[]): AskAnswer => {
        const previous = answers.find((answer) => answer.at === press.answer.at);
        return {
          ...(previous ?? press.answer),
          withdrawn_at: previous?.withdrawn_at ?? withdrawnAt,
        };
      };
      replaceQueryData<AskRead>(queryClient, ["ask-thread", id], (current) => {
        if (current === undefined) return undefined;
        const answers = current.answers ?? [];
        const taken = takenFrom(answers);
        const keepCurrent =
          current.ask.state === "resolved" ||
          editedAfter(current.ask.answer?.at ?? null, press.answer.at);
        return {
          ...(keepCurrent ? current : threadWithAsk(current, reopened)),
          answers: answers.some((answer) => answer.at === taken.at)
            ? answers.map((answer) => (answer.at === taken.at ? taken : answer))
            : [...answers, taken],
        };
      });
      const read = queryClient.getQueryData<AskRead>(["ask-thread", id]);
      restore(press, focus, takenFrom(read?.answers ?? []));
    }
    void queryClient.invalidateQueries({ queryKey: ["ask-thread", id] });
  };
  const write = useKeyedWrite({
    inline: true,
    label: (press: TakeBackPress) => `Take back the answer to “${press.ask.question}”`,
    request: (press: TakeBackPress) => takeBackAnswerRequest(press.ask.id, press.answer.at),
    subject: (press: TakeBackPress) => takeBackSubject(press.ask.id),
    target: () => undefined,
    write: (press: TakeBackPress, bounds) =>
      api.takeBackAnswer(press.ask.id, press.answer.at, bounds),
    onError: (_error, { ask }) => {
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", ask.id] });
    },
    onSettled: () => {
      pressed.current = false;
      if (submitGuard.held()) submitGuard.release();
    },
    drawnFor: takeBackSubject(ask.id),
    onKeptSuccess: (reopened, _write, { body }) => {
      const at = takenBackAt(body);
      const taken =
        at === undefined
          ? undefined
          : (answers.find((entry) => entry.at === at) ??
            (answer !== null && answer.at === at ? answer : undefined));
      if (taken === undefined) {
        void queryClient.invalidateQueries({ queryKey: ["ask-thread", ask.id] });
        return;
      }
      landed(reopened, { answer: taken, ask, keepsFocus: () => false });
    },
    onSuccess: (reopened, press) => landed(reopened, press),
  });
  useLayoutEffect(() => {
    const attempted = write.variables;
    if (attempted?.ask.id !== ask.id) return;
    const taken = answers.find(
      (entry) => entry.at === attempted.answer.at && entry.withdrawn_at != null
    );
    if (taken !== undefined) restore(attempted, attempted.keepsFocus(), taken);
  });
  const tried = write.variables;
  const failure =
    write.isError && tried?.ask.id === ask.id && tried !== restored.current
      ? takeBackFailure(
          { error: write.error, method: write.method },
          takeBackKind(tried.ask, tried.answer)
        ).message
      : null;
  const pending = write.isPending || write.keptPending;
  if (answer === null) return { control: undefined, failure, pending };
  const held = submitGuard.holds("take back");
  return {
    control: {
      held,
      label: ASK_RECORD_WORDS.take_back[takeBackKind(ask, answer)].label,
      pending,
      press: (event) => {
        if (pressed.current || pending || held) return;
        const button = event.currentTarget;
        submitGuard.send("take back", () => {
          pressed.current = true;
          armAcceptedHandOff(button);
          const focus = pressOfWrite();
          write.mutate({
            answer,
            ask,
            keepsFocus: () => pressLive(focus),
          });
        });
      },
    },
    failure,
    pending,
  };
}
