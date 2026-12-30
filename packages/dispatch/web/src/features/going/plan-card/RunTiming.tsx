import { useLayoutEffect, useRef } from "react";

import { rumMark } from "../../../lib/rum";
import { TIMING_MARK } from "../../../lib/timing-contract";
import type { RunModel } from "./PlanCard";

const pressed = new Map<string, number>();

/** Keeps the moment the person pressed for a run, by the run's id, for the run's timing mark. */
export function notePress(id: string, at: number): void {
  pressed.set(id, at);
}

interface Open {
  readonly pressedAt: number;
  stepAt?: number;
  wordAt?: number;
  done: boolean;
}

/**
 * Marks the page timing of one run a person started with a press: `bar-run` from the press to
 * its first step, its first word and its whole answer as painted, or `bar-plan` from the press to
 * the first row of its plan. A run that no press started, as a kept run opened again, marks
 * nothing.
 */
export function RunTiming({
  id,
  line,
  model,
}: {
  readonly id: string | undefined;
  readonly line: string;
  readonly model: RunModel;
}): null {
  const open = useRef<Open | undefined>(undefined);
  const planned = line === "do";
  useLayoutEffect(() => {
    if (open.current === undefined && id !== undefined) {
      const pressedAt = pressed.get(id);
      if (pressedAt === undefined) return;
      pressed.delete(id);
      open.current = { done: false, pressedAt };
    }
    const current = open.current;
    if (current === undefined || current.done) return;
    const now = performance.now();
    const since = (at: number) => Math.round(at - current.pressedAt);
    if (model.steps.length > 0) current.stepAt ??= now;
    if ((model.answer ?? model.reply ?? model.streamed ?? "").trim() !== "") current.wordAt ??= now;
    if (model.phase === "review" && (model.plan?.rows?.length ?? 0) > 0) {
      current.done = true;
      rumMark(TIMING_MARK.modelAid, {
        aid: "bar-plan",
        first_word_ms: since(now),
        outcome: "shown",
        whole_ms: since(now),
      });
    } else if (model.phase === "question" && current.wordAt !== undefined) {
      current.done = true;
      rumMark(TIMING_MARK.modelAid, {
        aid: "bar-run",
        first_word_ms: since(current.wordAt),
        outcome: "shown",
        whole_ms: since(now),
        ...(current.stepAt === undefined ? {} : { first_step_ms: since(current.stepAt) }),
      });
    } else if (model.ended || model.phase === "failure") {
      current.done = true;
      rumMark(TIMING_MARK.modelAid, {
        aid: planned ? "bar-plan" : "bar-run",
        outcome: model.failure?.own === true ? "stopped" : "failed",
      });
    }
  });
  useLayoutEffect(
    () => () => {
      const left = open.current;
      if (left === undefined || left.done) return;
      left.done = true;
      rumMark(TIMING_MARK.modelAid, {
        aid: planned ? "bar-plan" : "bar-run",
        outcome: "abandoned",
      });
    },
    [planned]
  );
  return null;
}
