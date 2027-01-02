import { createContext, type ReactNode } from "react";

export type HeadActs = (threadId: string, onMenuPress?: () => void) => ReactNode;

export const HeadActsContext = createContext<HeadActs>(() => null);

export type HeadMenuSection = (threadId: string, close: () => void) => ReactNode;

export const HeadMenuSectionContext = createContext<HeadMenuSection>(() => null);
