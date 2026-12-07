import { useEffect, useLayoutEffect, useRef, useState } from "react";

/** How many cards the list draws at first. */
const FIRST_STEP = 10;

/** How long a step's render and commit may take: each step is sized from what the step before it
 *  took per card, so the tasks that draw the list stay well under the page's long-task bound
 *  however heavy its cards are. */
const STEP_BUDGET_MS = 60;

/** The most cards one step draws, whatever the step before it took. */
const MOST_STEP = 40;

/**
 * How many of a list's `total` cards to draw now: `FIRST_STEP` at first, then more in each task
 * after the commit that drew the last ones, each step as many cards as `STEP_BUDGET_MS` holds at
 * the cost per card the step before it measured (`performance.now()`, from the task that asked
 * for the step to its commit), until every card is drawn. So the largest Conversation
 * (dispatch://INFRA-7630) is drawn in many short tasks rather than one commit of a thousand cards,
 * which held the page for seconds and crashed it, and the reader can scroll and press between
 * them. A new `resetKey` (another issue, another filter) starts again at `FIRST_STEP`; a `total`
 * that grows, as a page of older comments lands, goes on from where the count stands.
 */
export function useDrawnCount(total: number, resetKey: string): number {
  const [drawn, setDrawn] = useState({ count: FIRST_STEP, resetKey });
  const count = drawn.resetKey === resetKey ? drawn.count : FIRST_STEP;
  // The size of the next step, and the step out now: how many cards it adds and when it was
  // asked for, which its commit reads.
  const pace = useRef<{ size: number; out?: { added: number; askedAt: number } }>({
    size: FIRST_STEP,
  });
  useLayoutEffect(() => {
    const step = pace.current.out;
    if (step === undefined) return;
    pace.current.out = undefined;
    const perCard = Math.max(performance.now() - step.askedAt, 1) / Math.max(step.added, 1);
    pace.current.size = Math.min(MOST_STEP, Math.max(1, Math.floor(STEP_BUDGET_MS / perCard)));
  }, [count]);
  useEffect(() => {
    if (count >= total) return;
    // A task of its own, so the browser paints and takes input between two steps.
    const step = setTimeout(() => {
      const size = pace.current.size;
      pace.current.out = { added: Math.min(size, total - count), askedAt: performance.now() };
      setDrawn({ count: count + size, resetKey });
    }, 0);
    return () => clearTimeout(step);
  }, [count, resetKey, total]);
  return Math.min(count, total);
}
