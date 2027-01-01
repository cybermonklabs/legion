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

interface Step {
  readonly added: number;
  readonly askedAt: number;
}

interface Drawn {
  readonly cards: readonly { readonly id: string }[];
  readonly count: number;
  readonly resetKey: string;
  readonly step?: Step;
}

export function useDrawnCount(cards: readonly { readonly id: string }[], resetKey: string): number {
  const [drawn, setDrawn] = useState<Drawn>({ cards, count: FIRST_STEP, resetKey });
  const count =
    drawn.resetKey !== resetKey
      ? FIRST_STEP
      : drawn.cards === cards
        ? drawn.count
        : Math.max(drawn.count, covering(drawn.cards, drawn.count, cards));
  if (drawn.cards !== cards || drawn.resetKey !== resetKey) {
    setDrawn({ ...drawn, cards, count, resetKey });
  }
  const total = cards.length;
  const stepSize = useRef(FIRST_STEP);
  const step = drawn.step;
  useLayoutEffect(() => {
    if (step === undefined) return;
    const perCard = Math.max(performance.now() - step.askedAt, 1) / Math.max(step.added, 1);
    stepSize.current = Math.min(MOST_STEP, Math.max(1, Math.floor(STEP_BUDGET_MS / perCard)));
  }, [step]);
  useEffect(() => {
    if (count >= total) return;
    const next = setTimeout(() => {
      const size = stepSize.current;
      const asked = { added: Math.min(size, total - count), askedAt: performance.now() };
      setDrawn((current) => ({ ...current, count: count + size, step: asked }));
    }, 0);
    return () => clearTimeout(next);
  }, [count, total]);
  return Math.min(count, total);
}
