import { useEffect, useRef, useState } from "react";

import { draftMarkdown, revealRate, revealStep } from "./draft-reveal";

/** How long the whole text stays drawn as a draft once its words are all shown: the time the
 *  question's box takes to ease to the height of the text that takes its place (`useGrowingBox`),
 *  so that text takes the place with nothing left to move. */
const SETTLE_HOLD_MS = 200;
/** How long the whole text waits, at most, for the place that draws it next to draw it, such as
 *  a decision block's document text that a later read brings. */
const SETTLE_WAIT_MS = 3000;
/** How long a frame's last word, which the model may still be writing, waits for the next frame
 *  before it shows as it is. */
const LAST_WORD_WAIT_MS = 250;

export interface DraftReveal {
  /** The Markdown to draw in place of the question, undefined once the card draws its own. */
  readonly markdown: string | undefined;
  /** Whether words are still to come or to be shown, or the place that draws the whole text next
   *  does not draw it yet. */
  readonly revealing: boolean;
}

/** A model's draft drawn as a person reads it: frame is the newest frame's text, and settled the
 *  text the run wrote once the run ends (undefined while it has none). Words reach the newest
 *  frame at a steady pace between frames, and after the last frame they run on to the settled
 *  text, so the end draws no jump. The whole text stays the draft until settledDrawn says the
 *  place that draws it next shows it, or SETTLE_WAIT_MS passes. */
export function useDraftReveal(
  frame: string | undefined,
  settled: string | undefined,
  settledDrawn: boolean
): DraftReveal {
  const [shown, setShown] = useState<string | undefined>(undefined);
  const shownRef = useRef(shown);
  shownRef.current = shown;
  const target = frame ?? (shown === undefined ? undefined : settled);
  const whole = frame === undefined;
  const done = whole && shown !== undefined && shown === target;
  useEffect(() => {
    if (target === undefined) {
      setShown(undefined);
      return undefined;
    }
    if (window.matchMedia?.("(prefers-reduced-motion: reduce)").matches === true) {
      setShown(target);
      return undefined;
    }
    const rate = revealRate(target.length - (shownRef.current?.length ?? 0));
    let drawn = shownRef.current ?? "";
    let credit = 0;
    let last = performance.now();
    let pending = 0;
    let tail: number | undefined;
    const step = (now: number): void => {
      credit += (rate * (now - last)) / 1000;
      last = now;
      if (credit >= 1 || drawn.length === 0) {
        const next = revealStep(drawn, target, Math.max(credit, 1), whole);
        credit -= next.length - drawn.length;
        if (next === drawn && credit >= 1) {
          tail = window.setTimeout(() => setShown(target), LAST_WORD_WAIT_MS);
          return;
        }
        drawn = next;
        setShown(next);
        if (next === target) return;
      }
      pending = requestAnimationFrame(step);
    };
    pending = requestAnimationFrame(step);
    return () => {
      cancelAnimationFrame(pending);
      window.clearTimeout(tail);
    };
  }, [target, whole]);
  useEffect(() => {
    if (!done) return undefined;
    const release = window.setTimeout(
      () => setShown(undefined),
      settledDrawn ? SETTLE_HOLD_MS : SETTLE_WAIT_MS
    );
    return () => window.clearTimeout(release);
  }, [done, settledDrawn]);
  return {
    markdown: shown === undefined ? undefined : draftMarkdown(shown),
    revealing: shown !== undefined && target !== undefined && !(done && settledDrawn),
  };
}
