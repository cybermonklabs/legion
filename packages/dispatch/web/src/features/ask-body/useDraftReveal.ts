import { useEffect, useState } from "react";

/** How long the whole text stays drawn as a draft once the run's text is known: the time the
 *  question's box takes to ease to the height of the text that takes its place (`useGrowingBox`),
 *  so that text takes the place with nothing left to move. */
const SETTLE_HOLD_MS = 200;
/** How long the whole text waits, at most, for the place that draws it next to draw it, such as
 *  a decision block's document text that a later read brings. */
const SETTLE_WAIT_MS = 3000;

export interface DraftReveal {
  /** The Markdown to draw in place of the question, undefined once the card draws its own. */
  readonly markdown: string | undefined;
  /** Whether words are still to come, or the place that draws the whole text next does not draw
   *  it yet. */
  readonly revealing: boolean;
}

/** A model's draft drawn in place of the question: frame is the newest frame's text, and settled
 *  the text the card draws once the run ends (undefined while it has none), such as the rewrite
 *  Dispatch wrote, or the agent's wording where it wrote none. The settled text takes the last
 *  frame's place, and stays the draft until settledDrawn says the place that draws it next shows
 *  it, or SETTLE_WAIT_MS passes, so the hand-over draws no jump. */
export function useDraftReveal(
  frame: string | undefined,
  settled: string | undefined,
  settledDrawn: boolean
): DraftReveal {
  const [shown, setShown] = useState<string | undefined>(undefined);
  const target = frame ?? (shown === undefined ? undefined : settled);
  const done = frame === undefined && shown !== undefined && shown === target;
  useEffect(() => {
    setShown(target);
  }, [target]);
  useEffect(() => {
    if (!done) return undefined;
    const release = window.setTimeout(
      () => setShown(undefined),
      settledDrawn ? SETTLE_HOLD_MS : SETTLE_WAIT_MS
    );
    return () => window.clearTimeout(release);
  }, [done, settledDrawn]);
  return {
    markdown: shown,
    revealing: shown !== undefined && target !== undefined && !(done && settledDrawn),
  };
}
