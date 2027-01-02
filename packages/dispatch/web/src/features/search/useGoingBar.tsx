import { useEffect, useRef, useState } from "react";

import {
  AnswerNotKeptError,
  api,
  apiErrorMessage,
  isKeyCommitted,
  isKeyInFlight,
  isRefusal,
} from "../../api/client";
import { rumMark } from "../../lib/rum";
import { TIMING_MARK } from "../../lib/timing-contract";
import {
  answerSettled,
  freshAnswer,
  type GoingAnswer,
  streamGoingAnswer,
  timedFrame,
} from "../going/card/useGoingAnswer";
import { goingBounds } from "../going/going-store";
import { type RunContext, wireContext } from "../going/plan-card/run-api";

export interface CardInput {
  readonly context: RunContext;
  readonly words: string;
}

export interface CardTrial {
  readonly input: Readonly<{ current: CardInput }>;
  readonly login: string;
  readonly project: string;
  readonly words: string;
  readonly started: number;
  stopped?: boolean;
}

type CancelReason = "stopped" | "superseded";

interface Run {
  readonly controller: AbortController;
  answer: GoingAnswer;
  cancel?: CancelReason;
  firstWord?: number;
  reported?: boolean;
}

export function useGoingBar(trial: CardTrial) {
  const { input, login, project, words } = trial;
  const run = useRef<Run | undefined>(undefined);
  const [answer, setShown] = useState(() => freshAnswer(words));

  useEffect(() => {
    const timer = window.setTimeout(() => {
      if (trial.stopped) return;
      const active: Run = {
        answer: freshAnswer(words),
        controller: new AbortController(),
      };
      run.current = active;
      const show = (answer: GoingAnswer) => {
        active.answer = answer;
        if (run.current === active) setShown(answer);
      };
      show(active.answer);
      void (async () => {
        try {
          const request = await api.createGoingRequest(
            { context: wireContext(input.current.context), project, words },
            goingBounds(login)
          );
          active.answer = { ...active.answer, runId: request.id };
          if (active.cancel !== undefined) {
            await cancelRun(active, login).catch(() => {
              if (active.cancel === "stopped") show({ ...active.answer, stopFailed: true });
            });
            return;
          }
          show(active.answer);
          await streamGoingAnswer(
            request.id,
            (frame) => {
              if (active.controller.signal.aborted) return;
              show(timedFrame(active.answer, frame, trial.started, performance.now()));
            },
            active.controller.signal
          );
        } catch (error) {
          if (!active.controller.signal.aborted) {
            show({
              ...active.answer,
              state: "failed",
              unreachable: apiErrorMessage(error, "The connection to Dispatch ended."),
            });
          } else if (
            active.cancel === "stopped" &&
            active.answer.runId === undefined &&
            !isRefusal(error)
          ) {
            show({ ...active.answer, stopFailed: true });
          }
        }
      })();
    }, 0);
    return () => {
      window.clearTimeout(timer);
      const asked = run.current;
      if (asked === undefined) return;
      run.current = undefined;
      const superseded = input.current.words !== "" && input.current.words !== words;
      const outcome = superseded ? "replaced" : "abandoned";
      if (!asked.reported) rumMark(TIMING_MARK.modelAid, { aid: "bar-card", outcome });
      void stop(asked, superseded ? "superseded" : "stopped", login)?.catch(() => undefined);
    };
  }, [input, login, project, trial, words]);

  const recordPaintedAnswer = () => {
    const active = run.current;
    if (active === undefined || active.answer !== answer || active.reported) return;
    const ms = Math.round(performance.now() - trial.started);
    if (answer.text !== "") active.firstWord ??= ms;
    if (!answerSettled(answer)) return;
    active.reported = true;
    const outcome = answer.replaced
      ? "replaced"
      : answer.state === "stopped"
        ? "stopped"
        : answer.state === "ended" && active.firstWord !== undefined
          ? "shown"
          : "failed";
    rumMark(
      TIMING_MARK.modelAid,
      outcome === "shown" && active.firstWord !== undefined
        ? { aid: "bar-card", first_word_ms: active.firstWord, outcome, whole_ms: ms }
        : { aid: "bar-card", outcome: outcome === "shown" ? "failed" : outcome }
    );
  };

  const stoppable = !answerSettled(answer);
  const stopAnswer = (): boolean => {
    if (!stoppable || trial.stopped) return false;
    trial.stopped = true;
    const active = run.current;
    if (active === undefined) {
      setShown({ ...answer, state: "stopped" });
      return true;
    }
    void stop(active, "stopped", login)?.catch(() => {
      if (run.current === active) {
        active.answer = { ...active.answer, stopFailed: true };
        setShown(active.answer);
      }
    });
    active.answer = { ...active.answer, state: "stopped", waitingUntil: undefined };
    setShown(active.answer);
    return true;
  };
  return { answer, recordPaintedAnswer, stoppable, stopAnswer };
}

async function cancelRun(run: Run, login: string | undefined): Promise<void> {
  const { runId } = run.answer;
  const reason = run.cancel;
  if (runId === undefined || reason === undefined) return;
  const bounds = goingBounds(login);
  try {
    await api.cancelGoingRequest(runId, reason, bounds);
  } catch (error) {
    if (isRefusal(error)) throw error;
    await api.cancelGoingRequest(runId, reason, bounds).catch((again: unknown) => {
      if (!isTakenUnderItsKey(again)) throw again;
    });
  }
}

function isTakenUnderItsKey(error: unknown): boolean {
  return isKeyCommitted(error) || isKeyInFlight(error) || error instanceof AnswerNotKeptError;
}

function stop(
  run: Run,
  reason: CancelReason,
  login: string | undefined
): Promise<void> | undefined {
  if (run.cancel !== undefined || answerSettled(run.answer)) return;
  run.cancel = reason;
  run.controller.abort();
  return cancelRun(run, login);
}
