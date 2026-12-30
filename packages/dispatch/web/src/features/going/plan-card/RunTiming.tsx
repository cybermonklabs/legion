import { createContext, type ReactNode, useContext, useLayoutEffect } from "react";

import { rumMark } from "../../../lib/rum";
import { TIMING_MARK } from "../../../lib/timing-contract";
import type { RunModel } from "./PlanCard";

type Ending = "abandoned" | "failed" | "stopped";

/**
 * The page timing of one press that starts a run: `bar-plan` for a change, timed to the first
 * plan row painted, and `bar-run` for an Ask, timed to its first step, its first word and its
 * whole answer painted. `end` ends it with no time, as when the run could not start. It sends
 * one action, however it ends.
 */
export interface PressTiming {
  readonly end: (outcome: Ending) => void;
}

interface Timing extends PressTiming {
  readonly aid: "bar-plan" | "bar-run";
  readonly pressedAt: number;
  done: boolean;
  moving: boolean;
  stepAt?: number;
  views: number;
  wordAt?: number;
}

/** Starts the timing of a press of Enter on a line: `do` is a change, any other line an Ask. */
export function pressTiming(line: string, pressedAt: number): PressTiming {
  const timing: Timing = {
    aid: line === "do" ? "bar-plan" : "bar-run",
    done: false,
    end: (outcome) => {
      if (timing.done) return;
      timing.done = true;
      rumMark(TIMING_MARK.modelAid, { aid: timing.aid, outcome });
    },
    moving: false,
    pressedAt,
    views: 0,
  };
  return timing;
}

const passed = new Map<string, Timing>();

/**
 * Keeps a press's timing for the view that opens its run next, as the side panel does with a run
 * it started or one the bar moved to it. The view that has it now ends nothing when it closes.
 */
export function passTiming(id: string, press: PressTiming): void {
  const timing = press as Timing;
  timing.moving = true;
  passed.set(id, timing);
}

/** Gives the view that opens a run the timing passed to it, once. */
export function takeTiming(id: string): PressTiming | undefined {
  const timing = passed.get(id);
  passed.delete(id);
  return timing;
}

/** Ends a passed timing that no view took, as when the panel closed before it opened the run. */
export function dropTiming(id: string): void {
  const timing = passed.get(id);
  passed.delete(id);
  timing?.end("abandoned");
}

type Painted = (words: string, final: boolean) => void;

const PaintedWords = createContext<Painted | undefined>(undefined);

/** What a run's words call each time they are painted, and whether they are the final answer. */
export function usePaintedWords(): Painted | undefined {
  return useContext(PaintedWords);
}

/** Ends a press whose final words show: shown with its times for an Ask, answered for a change. */
function finish(timing: Timing, at: number): void {
  if (timing.aid === "bar-run") shown(timing, at);
  else if (!timing.done) {
    timing.done = true;
    rumMark(TIMING_MARK.modelAid, { aid: "bar-plan", outcome: "answered" });
  }
}

const blank = (words: string | undefined) => (words ?? "").trim() === "";

/**
 * A run that ended done, with its every event read and no final reply, ends on the words it showed
 * before a plan that never came. They are its whole answer from the moment its end is read.
 */
function endsOnAnswer(model: RunModel): boolean {
  return model.phase === "question" && model.endRead === true && blank(model.reply);
}

function shown(timing: Timing, at: number): void {
  if (timing.done) return;
  timing.done = true;
  const since = (when: number) => Math.round(when - timing.pressedAt);
  rumMark(
    TIMING_MARK.modelAid,
    timing.aid === "bar-plan"
      ? { aid: "bar-plan", first_word_ms: since(at), outcome: "shown", whole_ms: since(at) }
      : {
          aid: "bar-run",
          first_word_ms: since(timing.wordAt ?? at),
          outcome: "shown",
          whole_ms: since(at),
          ...(timing.stepAt === undefined ? {} : { first_step_ms: since(timing.stepAt) }),
        }
  );
}

/**
 * Times the run its children show for the press that started it. A run with no press, as a kept
 * run opened again, times nothing. A press whose view closes before the run shows anything ends
 * abandoned, unless it was passed to another view.
 */
export function RunTiming({
  children,
  model,
  press,
}: {
  readonly children: ReactNode;
  readonly model: RunModel;
  readonly press: PressTiming | undefined;
}): ReactNode {
  const timing = press as Timing | undefined;
  useLayoutEffect(() => {
    if (timing === undefined) return;
    timing.moving = false;
    timing.views += 1;
    return () => {
      timing.views -= 1;
      // React's StrictMode unmounts and mounts a view again at once: end only a press that no
      // view shows after that.
      queueMicrotask(() => {
        if (timing.views === 0 && !timing.moving) timing.end("abandoned");
      });
    };
  }, [timing]);
  useLayoutEffect(() => {
    if (timing === undefined || timing.done) return;
    const now = performance.now();
    if (model.steps.length > 0) timing.stepAt ??= now;
    if (model.phase === "review" && (model.plan?.rows?.length ?? 0) > 0) shown(timing, now);
    else if (model.phase === "failure")
      timing.end(model.failure?.own === true ? "stopped" : "failed");
    else if (endsOnAnswer(model)) {
      if (blank(model.answer)) timing.end("failed");
      else finish(timing, now);
    }
  });
  const painted: Painted = (words, final) => {
    if (timing === undefined || timing.done || words.trim() === "") return;
    const now = performance.now();
    if (model.steps.length > 0) timing.stepAt ??= now;
    timing.wordAt ??= now;
    if (final) finish(timing, now);
  };
  return <PaintedWords.Provider value={painted}>{children}</PaintedWords.Provider>;
}
