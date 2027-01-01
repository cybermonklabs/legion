import { useQueryClient } from "@tanstack/react-query";

import { api } from "../../api/client";
import { inboxThreadsKey } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { Ask, AskAnswer, AskRead } from "../../api/types";
import type { WriteFailure } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { takeBackFailure } from "./answer-failure";
import { invalidateOwnerReads } from "./owner-reads";

interface TakeBackPress {
  readonly answer: AskAnswer;
  readonly ask: Ask;
}

export interface TakeBack {
  readonly failure: WriteFailure | null;
  readonly pending: boolean;
  readonly press: () => void;
}

export function takeBackSubject(askId: string): string {
  return `take-back:${askId}`;
}

export function answerTakenBack(
  answer: AskAnswer | null,
  answers: readonly AskAnswer[] | null | undefined,
  takenBackAt: string | undefined
): boolean {
  if (answer === null) return false;
  if (answer.at === takenBackAt) return true;
  return (answers ?? []).some((entry) => entry.at === answer.at && entry.withdrawn_at != null);
}

export function useTakeBackAnswer({
  answer,
  ask,
  onRefused,
  onTakenBack,
}: {
  readonly answer: AskAnswer | null;
  readonly ask: Ask;
  readonly onRefused: (error: Error) => void;
  readonly onTakenBack: (answer: AskAnswer) => void;
}): TakeBack | undefined {
  const queryClient = useQueryClient();
  const write = useKeyedWrite({
    inline: true,
    label: ({ ask: taken }: TakeBackPress) => `Take back the answer to “${taken.question}”`,
    method: "PUT",
    subject: ({ ask: taken }: TakeBackPress) => takeBackSubject(taken.id),
    write: ({ answer: taken, ask: from }: TakeBackPress, bounds) =>
      api.takeBackAnswer(from.id, taken.at, bounds),
    onError: (error) => onRefused(error),
    onSuccess: (reopened, { answer: taken, ask: from }) => {
      if (reopened !== null) {
        replaceQueryData<AskRead>(queryClient, ["ask-thread", from.id], (current) =>
          current === undefined
            ? undefined
            : {
                ...current,
                ask: {
                  ...reopened,
                  question_document:
                    reopened.question_document === undefined
                      ? current.ask.question_document
                      : reopened.question_document,
                },
              }
        );
      }
      onTakenBack(taken);
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", from.id] });
      void queryClient.invalidateQueries({ queryKey: ["me", "answers"] });
      void queryClient.invalidateQueries({ queryKey: inboxThreadsKey });
      void invalidateOwnerReads(queryClient, from);
    },
  });
  if (answer === null) return undefined;
  return {
    failure: write.isError ? takeBackFailure({ error: write.error, method: write.method }) : null,
    pending: write.isPending,
    press: () => {
      if (write.isPending) return;
      write.mutate({ answer, ask });
    },
  };
}
