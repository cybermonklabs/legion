import { useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useRef } from "react";

import { api, takeBackAnswerRequest } from "../../api/client";
import { dispatchNow } from "../../api/dispatch-clock";
import { inboxThreadsKey } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { Ask, AskAnswer, AskRead } from "../../api/types";
import { armAcceptedHandOff, pressLive, pressOfWrite } from "../../components/focus-place";
import type { AnswerTakeBackControl } from "../ask-body/AskCompletionCard";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { takeBackFailure } from "./answer-failure";
import { invalidateOwnerReads } from "./owner-reads";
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
  const pressed = useRef(false);
  const restored = useRef<TakeBackPress | undefined>(undefined);
  const restore = (press: TakeBackPress, focus: boolean, taken: AskAnswer) => {
    if (restored.current === press) return;
    restored.current = press;
    onTakenBack(press, focus, taken);
    void queryClient.invalidateQueries({ queryKey: ["me", "answers"] });
    void queryClient.invalidateQueries({ queryKey: inboxThreadsKey });
    void invalidateOwnerReads(queryClient, press.ask);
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
    },
    onSuccess: (reopened, press) => {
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
    },
  });
  useLayoutEffect(() => {
    const attempted = write.variables;
    if (attempted?.ask.id !== ask.id) return;
    const taken = answers.find(
      (entry) => entry.at === attempted.answer.at && entry.withdrawn_at != null
    );
    if (taken !== undefined) restore(attempted, attempted.keepsFocus(), taken);
  });
  const failure =
    write.isError && write.variables?.ask.id === ask.id && write.variables !== restored.current
      ? takeBackFailure({ error: write.error, method: write.method }).message
      : null;
  const pending = write.isPending;
  if (answer === null) return { control: undefined, failure, pending };
  return {
    control: {
      pending,
      press: (event) => {
        if (pressed.current || write.isPending) return;
        pressed.current = true;
        armAcceptedHandOff(event.currentTarget);
        const focus = pressOfWrite();
        write.mutate({
          answer,
          ask,
          keepsFocus: () => pressLive(focus),
        });
      },
    },
    failure,
    pending,
  };
}
