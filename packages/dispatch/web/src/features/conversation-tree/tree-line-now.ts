import { createContext, useContext, useSyncExternalStore } from "react";

import type { TreeLineStore } from "./tree-line-store";
import type { Line } from "./tree-lines";

const LinesNowContext = createContext<Pick<TreeLineStore, "lineOf" | "subscribe">>({
  lineOf: () => undefined,
  subscribe: () => () => undefined,
});

export const LinesNowProvider = LinesNowContext.Provider;

export function useLineNow(key: string): Line | undefined {
  const { lineOf, subscribe } = useContext(LinesNowContext);
  const read = () => lineOf(key);
  return useSyncExternalStore(subscribe, read, read);
}
