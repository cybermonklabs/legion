import { createContext, type ReactNode } from "react";

export type HeadActs = (threadId: string, onMenuPress?: () => void) => ReactNode;

export const HeadActsContext = createContext<HeadActs>(() => null);
