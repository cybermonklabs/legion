import { useEffect, useLayoutEffect, useRef, useState } from "react";

import { api, apiErrorMessage, isRefusal } from "../../api/client";
import { rumMark } from "../../lib/rum";
import { TIMING_MARK } from "../../lib/timing-contract";
import {
  answerSettled,
  freshAnswer,
  type GoingAnswer,
  streamGoingAnswer,
  withFrame,
} from "../going/card/useGoingAnswer";
import { goingBounds } from "../going/going-store";

export interface CardInput {
  readonly context: { path: string; project: string; issue: string; block: string };
  readonly words: string;
}

export interface CardTrial {
  readonly input: Readonly<{ current: CardInput }>;
  readonly login: string;
  readonly project: string;
  readonly words: string;
  readonly started: number;
  stopped?: boolean;
  stop?: () => boolean;
}

type CancelReason = "stopped" | "superseded";

interface Run {
  readonly controller: AbortController;
  readonly wordStart: number;
  answer: GoingAnswer;
  cancel?: CancelReason;
  firstWord?: number;
  reported?: boolean;
}

export function useGoingBar(trial: CardTrial) {
  const { input, login, project, words } = trial;
  const run = useRef<Run | undefined>(undefined);
  const [answer, setShown] = useState(() => {
    const first = freshAnswer(words, false);
    return trial.stopped ? { ...first, state: "stopped" as const } : first;
  });

  useEffect(() => {
    let asked: Run | undefined;
    const timer = window.setTimeout(() => {
      if (trial.stopped) return;
      const active: Run = {
        answer: freshAnswer(words, false),
        controller: new AbortController(),
        wordStart: trial.started,
      };
      asked = active;
      run.current = active;
      const show = (answer: GoingAnswer) => {
        active.answer = answer;
        if (run.current === active) setShown(answer);
      };
      show(active.answer);
      void (async () => {
        try {
          const request = await api.createGoingRequest(
            { context: input.current.context, project, words },
            goingBounds(login)
          );
          active.answer = { ...active.answer, runId: request.id };
          if (active.cancel !== undefined) {
            // Stop was pressed before creation returned the id. Only this cancellation
            // request, not the aborted stream read, can report a failed stop.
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
              show(withFrame(active.answer, frame));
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
            // The server may have accepted the question before the connection dropped.
            show({ ...active.answer, stopFailed: true });
          }
        }
      })();
    }, 0);
    return () => {
      window.clearTimeout(timer);
      if (asked === undefined) return;
      // Clear ownership before closing the read, including when the response to the POST is late.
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
    const ms = Math.round(performance.now() - active.wordStart);
    if (answer.text !== "") active.firstWord ??= ms;
    if (!answerSettled(answer)) return;
    active.reported = true;
    if (answer.replaced) {
      rumMark(TIMING_MARK.modelAid, { aid: "bar-card", outcome: "replaced" });
    } else if (answer.state === "stopped") {
      rumMark(TIMING_MARK.modelAid, { aid: "bar-card", outcome: "stopped" });
    } else if (answer.state === "ended" && active.firstWord !== undefined) {
      rumMark(TIMING_MARK.modelAid, {
        aid: "bar-card",
        first_word_ms: active.firstWord,
        outcome: "shown",
        whole_ms: ms,
      });
    } else {
      rumMark(TIMING_MARK.modelAid, { aid: "bar-card", outcome: "failed" });
    }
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
  useLayoutEffect(() => {
    trial.stop = stopAnswer;
    return () => {
      delete trial.stop;
    };
  });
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
    await api.cancelGoingRequest(runId, reason, bounds);
  }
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
