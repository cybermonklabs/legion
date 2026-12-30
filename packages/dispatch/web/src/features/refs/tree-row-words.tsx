import { createContext, type ReactNode, useCallback, useContext, useRef } from "react";

export type HoldsTreeRow = (address: string) => boolean;

const TreeRowWords = createContext<ReadonlyMap<string, string> | undefined>(undefined);
const TreeRowHeld = createContext<HoldsTreeRow | undefined>(undefined);

export function TreeRowWordsHeld({
  children,
  words,
}: {
  readonly children: ReactNode;
  readonly words: ReadonlyMap<string, string>;
}): ReactNode {
  const now = useRef(words);
  now.current = words;
  const holds = useCallback((address: string) => now.current.has(address), []);
  return (
    <TreeRowHeld.Provider value={holds}>
      <TreeRowWords.Provider value={words}>{children}</TreeRowWords.Provider>
    </TreeRowHeld.Provider>
  );
}

export function useTreeRowWords(address: string | undefined): string | undefined {
  const held = useContext(TreeRowWords);
  return address === undefined ? undefined : held?.get(address);
}

export function useHoldsTreeRow(): HoldsTreeRow | undefined {
  return useContext(TreeRowHeld);
}
