import { type RefObject, useRef, useState } from "react";

import { cardInMargin, useCardHold } from "./useCardHold";
import type { MarginTab } from "./useMarginItems";

export interface CardReturn {
  readonly pressed: (key: string) => void;
  readonly target: () => HTMLElement | null | undefined;
}

export function useCardReturn({
  listShown,
  margin,
  openThread,
  tab,
  withoutCard,
}: {
  listShown: boolean;
  margin: RefObject<HTMLElement | null>;
  openThread: string | undefined;
  tab: MarginTab;
  withoutCard: () => HTMLElement | null;
}): CardReturn {
  const pressedCard = useRef<string | undefined>(undefined);
  const lastThread = useRef<string | undefined>(undefined);
  if (openThread !== undefined) lastThread.current = openThread;
  const [held, setHeld] = useState<{ itemId: string; key: number }>();
  const placed = useRef(true);
  useCardHold({
    card: held,
    composerOpen: false,
    margin,
    placed,
    sheetExpanded: listShown,
    tab,
  });
  return {
    pressed: (key) => {
      const box = margin.current;
      const focused = document.activeElement;
      const near = focused === null || focused.contains(box) || box?.contains(focused) === true;
      pressedCard.current = near ? key : undefined;
    },
    target: () => {
      const box = margin.current;
      const key = pressedCard.current;
      if (box === null || key === undefined || key !== lastThread.current) return undefined;
      if (!listShown) return null;
      const card = cardInMargin(box, key);
      if (card === null) return withoutCard() ?? undefined;
      const button = card.querySelector<HTMLElement>('button[aria-expanded="false"]');
      if (button === null) return undefined;
      setHeld((last) => ({ itemId: key, key: (last?.key ?? 0) + 1 }));
      return button;
    },
  };
}
