import { createContext, type ReactNode, useContext } from "react";

import { useCardReadHold } from "../writes/read-hold";

export interface HeadPin {
  readonly pinned: boolean;
  readonly toggle: () => void;
}

export type HeadActs = (threadId: string) => HeadPin | null;

export const HeadActsContext = createContext<HeadActs>(() => null);

export type HeadMenuSection = (threadId: string, close: () => void) => ReactNode;

export const HeadMenuSectionContext = createContext<HeadMenuSection>(() => null);

export function useHeadPin(threadId: string | undefined): HeadPin | null {
  const acts = useContext(HeadActsContext);
  const readHeld = useCardReadHold();
  const pin = threadId === undefined ? null : acts(threadId);
  if (pin === null) return null;
  return {
    pinned: pin.pinned,
    toggle: () => {
      if (!readHeld()) pin.toggle();
    },
  };
}
