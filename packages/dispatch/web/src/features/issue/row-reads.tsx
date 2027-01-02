import { hashKey, type QueryKey } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useContext,
  useLayoutEffect,
  useState,
  useSyncExternalStore,
} from "react";

import { type PageRead, useCachedReads } from "../../api/page-error";

interface RowReads {
  readonly add: (hashes: readonly string[]) => () => void;
  readonly all: () => readonly string[];
  readonly subscribe: (changed: () => void) => () => void;
}

function createRowReads(): RowReads {
  const parts = new Set<readonly string[]>();
  const listeners = new Set<() => void>();
  let all: readonly string[] = [];
  const gather = () => {
    all = [...new Set([...parts].flat())];
    for (const changed of listeners) changed();
  };
  return {
    add: (hashes) => {
      parts.add(hashes);
      gather();
      return () => {
        parts.delete(hashes);
        gather();
      };
    },
    all: () => all,
    subscribe: (changed) => {
      listeners.add(changed);
      return () => void listeners.delete(changed);
    },
  };
}

const RowReadsContext = createContext(createRowReads());

/** Keeps the reads that the rows of one issue page's shown view are drawn from, for that page's
 *  one line over a failed refresh. */
export function RowReadsProvider({ children }: { readonly children: ReactNode }): ReactNode {
  const [reads] = useState(createRowReads);
  return <RowReadsContext.Provider value={reads}>{children}</RowReadsContext.Provider>;
}

/** Names the reads that the calling view draws its rows from, for as long as it is drawn. */
export function useRowReads(queryKeys: readonly QueryKey[]): void {
  const { add } = useContext(RowReadsContext);
  const named = JSON.stringify(queryKeys.map((key) => hashKey(key)));
  useLayoutEffect(() => add(JSON.parse(named)), [add, named]);
}

/** The reads that the shown view has named with {@link useRowReads}. */
export function useShownRowReads(): readonly PageRead[] {
  const { all, subscribe } = useContext(RowReadsContext);
  return useCachedReads(useSyncExternalStore(subscribe, all));
}
