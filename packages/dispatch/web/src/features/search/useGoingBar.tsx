import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";

import { api, apiErrorMessage, isRefusal } from "../../api/client";
import { goingCapabilityQuery } from "../../api/queries";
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
import { MEANING_PAUSE_MS } from "./useTieredSearch";

interface CardInput {
  context: { path: string; project: string; issue: string; block: string };
  enabled: boolean;
  login: string | undefined;
  project: string;
  words: string;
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

export function useGoingBar(input: CardInput) {
  const capability = useQuery(goingCapabilityQuery());
  const configured = capability.data?.answer.configured;
  const { enabled, login, project, words } = input;
  const canAsk = enabled && configured === true && login !== undefined;
  const latest = useRef(input);
  latest.current = input;
  const run = useRef<Run | undefined>(undefined);
  const [shown, setShown] = useState<GoingAnswer>();

  useEffect(() => {
    if (!canAsk) return;
    let asked: Run | undefined;
    const timer = window.setTimeout(() => {
      const active: Run = {
        answer: freshAnswer(words, false),
        controller: new AbortController(),
        wordStart: performance.now(),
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
            { context: latest.current.context, project, words },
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
    }, MEANING_PAUSE_MS);
    return () => {
      window.clearTimeout(timer);
      if (asked === undefined) return;
      // Clear ownership before closing the read, including when the response to the POST is late.
      run.current = undefined;
      const superseded = latest.current.words !== "" && latest.current.words !== words;
      const outcome = superseded ? "replaced" : "abandoned";
      if (!asked.reported) rumMark(TIMING_MARK.modelAid, { aid: "bar-card", outcome });
      void stop(asked, superseded ? "superseded" : "stopped", login)?.catch(() => undefined);
    };
  }, [canAsk, login, project, words]);

  const answer = canAsk && shown?.words === words ? shown : undefined;
  const recordPaintedAnswer = () => {
    const active = run.current;
    if (answer === undefined || active === undefined || active.answer !== answer || active.reported)
      return;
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

  const stoppable = answer !== undefined && !answerSettled(answer);
  return {
    answer,
    answersOff: enabled && configured === false,
    canAsk,
    recordPaintedAnswer,
    stoppable,
    stopAnswer: () => {
      const active = run.current;
      if (active === undefined || !stoppable) return;
      void stop(active, "stopped", login)?.catch(() => {
        if (run.current === active) {
          active.answer = { ...active.answer, stopFailed: true };
          setShown(active.answer);
        }
      });
      active.answer = { ...active.answer, state: "stopped", waitingUntil: undefined };
      setShown(active.answer);
    },
  };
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
