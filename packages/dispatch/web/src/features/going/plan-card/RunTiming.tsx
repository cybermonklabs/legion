import { createContext, type ReactNode, useContext, useLayoutEffect, useRef } from "react";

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

/** One hand-over of a press's timing to the view that opens its run next. */
export interface TimingPass {
  readonly timing: PressTiming;
}

const passed = new Map<string, TimingPass>();

/**
 * Keeps a press's timing for the view that opens its run next, as the side panel does with a run
 * it started or one the bar moved to it. The view that has it now ends nothing when it closes.
 */
export function passTiming(id: string, press: PressTiming): TimingPass {
  const timing = press as Timing;
  timing.moving = true;
  const pass = { timing };
  passed.set(id, pass);
  return pass;
}

/** The hand-over of a run's timing that waits for a view now, if any. */
export function passOf(id: string): TimingPass | undefined {
  return passed.get(id);
}

/** Gives the view that opens a run the timing passed to it, once. */
export function takeTiming(id: string): PressTiming | undefined {
  const pass = passed.get(id);
  passed.delete(id);
  return pass?.timing;
}

/**
 * Ends a passed timing that no view took, as when the panel closed before it opened the run. It
 * drops only that hand-over: when a view took it and the run's timing was passed again, the new
 * hand-over stays.
 */
export function dropTiming(id: string, pass: TimingPass): void {
  if (passed.get(id) !== pass) return;
  passed.delete(id);
  pass.timing.end("abandoned");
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
 * When a run that ended done, with its every event read and no final reply, ends on the words it
 * showed before a plan that never came: they are its whole answer from when its end was read, or
 * from their paint if that came later.
 */
function answerEndsAt(model: RunModel): number | undefined {
  return model.phase === "question" && blank(model.reply) ? model.endReadAt : undefined;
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
  // The newest model, for words that paint in a child's effect or after this render, and when each
  // words first painted, so a done run ends on its earlier words only once they show.
  const latest = useRef(model);
  latest.current = model;
  const paintedAt = useRef(new Map<string, number>());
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
    else {
      const endsAt = answerEndsAt(model);
      if (endsAt === undefined) return;
      const shownAt = paintedAt.current.get(model.answer ?? "");
      if (blank(model.answer)) timing.end("failed");
      else if (shownAt !== undefined) finish(timing, Math.max(shownAt, endsAt));
    }
  });
  const painted: Painted = (words, final) => {
    if (timing === undefined || timing.done || words.trim() === "") return;
    const now = performance.now();
    const current = latest.current;
    if (current.steps.length > 0) timing.stepAt ??= now;
    timing.wordAt ??= now;
    if (!paintedAt.current.has(words)) paintedAt.current.set(words, now);
    const endsAt = answerEndsAt(current);
    if (final) finish(timing, now);
    else if (endsAt !== undefined && words === current.answer)
      finish(timing, Math.max(now, endsAt));
  };
  return <PaintedWords.Provider value={painted}>{children}</PaintedWords.Provider>;
}
