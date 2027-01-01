import { createContext } from "react";

export interface HeadPin {
  readonly pinned: boolean;
  readonly toggle: () => void;
}

export type HeadActs = (threadId: string) => HeadPin | null;

export const HeadActsContext = createContext<HeadActs>(() => null);
