import { createContext, type ReactNode } from "react";

export type HeadActs = (threadId: string) => ReactNode;

export const HeadActsContext = createContext<HeadActs>(() => null);
