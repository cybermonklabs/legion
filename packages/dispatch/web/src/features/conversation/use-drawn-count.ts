import { useEffect, useLayoutEffect, useRef, useState } from "react";

const FIRST_STEP = 10;

const STEP_BUDGET_MS = 25;

const MOST_STEP = 15;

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

export function useDrawnCount(cards: readonly { readonly id: string }[], resetKey: string): number {
  const [drawn, setDrawn] = useState({ cards, count: FIRST_STEP, resetKey });
  const count =
    drawn.resetKey !== resetKey
      ? FIRST_STEP
      : drawn.cards === cards
        ? drawn.count
        : Math.max(drawn.count, covering(drawn.cards, drawn.count, cards));
  if (drawn.cards !== cards || drawn.resetKey !== resetKey) setDrawn({ cards, count, resetKey });
  const total = cards.length;
  const pace = useRef<{ size: number; out?: { added: number; askedAt: number } }>({
    size: FIRST_STEP,
  });
  // biome-ignore lint/correctness/useExhaustiveDependencies: `count` is the trigger: the commit that draws a step's cards ends that step's measure, which reads only `pace`
  useLayoutEffect(() => {
    const step = pace.current.out;
    if (step === undefined) return;
    pace.current.out = undefined;
    const perCard = Math.max(performance.now() - step.askedAt, 1) / Math.max(step.added, 1);
    pace.current.size = Math.min(MOST_STEP, Math.max(1, Math.floor(STEP_BUDGET_MS / perCard)));
  }, [count]);
  useEffect(() => {
    if (count >= total) return;
    const step = setTimeout(() => {
      const size = pace.current.size;
      pace.current.out = { added: Math.min(size, total - count), askedAt: performance.now() };
      setDrawn((current) => ({ ...current, count: count + size }));
    }, 0);
    return () => clearTimeout(step);
  }, [count, total]);
  return Math.min(count, total);
}
