import { hashKey, type QueryKey } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useContext,
  useLayoutEffect,
  useState,
  useSyncExternalStore,
} from "react";

import { type PageRead, useCachedReads } from "../api/page-error";
import { PanelShown } from "../components/KeptPanel";
import { RefreshFailed } from "../components/RefreshFailed";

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

const noPage = createRowReads();
const RowReadsContext = createContext(noPage);

export function RowReadsProvider({ children }: { readonly children: ReactNode }): ReactNode {
  const [reads] = useState(createRowReads);
  return <RowReadsContext.Provider value={reads}>{children}</RowReadsContext.Provider>;
}

export function ShownRowReads({
  children,
  shown,
}: {
  readonly children: ReactNode;
  readonly shown: boolean;
}): ReactNode {
  const page = useContext(RowReadsContext);
  const [hidden] = useState(createRowReads);
  return (
    <RowReadsContext.Provider value={shown ? page : hidden}>{children}</RowReadsContext.Provider>
  );
}

function useCountedReads(hashes: readonly string[]): void {
  const { add } = useContext(RowReadsContext);
  const named = JSON.stringify(hashes);
  useLayoutEffect(() => add(JSON.parse(named)), [add, named]);
}

export function useRowReads(queryKeys: readonly QueryKey[]): void {
  useCountedReads(queryKeys.map((key) => hashKey(key)));
}

export function PartRefreshFailed({
  reads,
  what,
}: {
  readonly reads: readonly PageRead[];
  readonly what: string;
}): ReactNode {
  const shown = useContext(PanelShown);
  useCountedReads(shown ? reads.map(({ hash }) => hash) : []);
  return useContext(RowReadsContext) === noPage ? (
    <RefreshFailed reads={reads} what={what} />
  ) : null;
}

export function useShownRowReads(): readonly PageRead[] {
  const { all, subscribe } = useContext(RowReadsContext);
  return useCachedReads(useSyncExternalStore(subscribe, all));
}
