import { useEffect, useLayoutEffect, useRef, useState } from "react";

/** How many cards the list draws at first. */
const FIRST_STEP = 10;

/** How long a step's render and commit may take: each step is sized from what the step before it
 *  took per card, so the tasks that draw the list stay well under the page's long-task bound
 *  however heavy its cards are. */
const STEP_BUDGET_MS = 25;

/** The most cards one step draws, whatever the step before it took. */
const MOST_STEP = 15;

/** How many of `cards` to draw so that each of the first `count` of `before` that `cards` still
 *  holds is among them: up to the last of those, wherever cards listed above it moved it. */
function covering(
  before: readonly { readonly id: string }[],
  count: number,
  cards: readonly { readonly id: string }[]
): number {
  const drawn = new Set(before.slice(0, count).map((card) => card.id));
  for (let index = cards.length - 1; index >= 0; index -= 1) {
    if (drawn.has(cards[index]?.id ?? "")) return index + 1;
  }
  return 0;
}

/**
 * How many of a list's `cards` to draw now: `FIRST_STEP` at first, then more in each task after
 * the commit that drew the last ones, each step as many cards as `STEP_BUDGET_MS` holds at the
 * cost per card the step before it measured (`performance.now()`, from the task that asked for the
 * step to its commit), until every card is drawn. So the largest Conversation is drawn in many
 * short tasks rather than one commit of a thousand cards, which would hold the page for seconds,
 * and the reader can scroll and press between them. A new `resetKey` (another issue, another
 * filter) starts again at `FIRST_STEP`. Under one `resetKey` a card drawn stays drawn while
 * `cards` holds it: cards listed above it (a new conversation, one whose activity moved it up)
 * carry the count on past it, and cards that grow the list below, as a page of older comments
 * lands, are drawn by the steps from where the count stands.
 *
 * The steps draw no card past the first `drawable` of `cards`, and go on from there once
 * `drawable` rises: the Conversation's cards past its first ones wait so for the first answer of
 * the names they draw (`DrawnTurns`). A card drawn stays drawn whatever `drawable` says.
 */
export function useDrawnCount(
  cards: readonly { readonly id: string }[],
  resetKey: string,
  drawable: number
): number {
  const [drawn, setDrawn] = useState({ cards, count: FIRST_STEP, resetKey });
  const count =
    drawn.resetKey !== resetKey
      ? FIRST_STEP
      : drawn.cards === cards
        ? drawn.count
        : Math.max(drawn.count, covering(drawn.cards, drawn.count, cards));
  // The count for the list as it is now, held before any child draws from it (React's state from
  // the render before).
  if (drawn.cards !== cards || drawn.resetKey !== resetKey) setDrawn({ cards, count, resetKey });
  const total = cards.length;
  // The steps' end: every card, or the first `drawable` of them.
  const limit = Math.min(drawable, total);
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
    if (count >= limit) return;
    // A task of its own, so the browser paints and takes input between two steps.
    const step = setTimeout(() => {
      const added = Math.min(pace.current.size, limit - count);
      pace.current.out = { added, askedAt: performance.now() };
      setDrawn((current) => ({ ...current, count: count + added }));
    }, 0);
    return () => clearTimeout(step);
  }, [count, limit]);
  return Math.min(count, total);
}
