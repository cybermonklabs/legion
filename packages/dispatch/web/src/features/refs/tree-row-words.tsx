import { createContext, type ReactNode, useContext } from "react";

const TreeRowWords = createContext<ReadonlyMap<string, string> | undefined>(undefined);

export function TreeRowWordsHeld({
  children,
  words,
}: {
  readonly children: ReactNode;
  readonly words: ReadonlyMap<string, string>;
}): ReactNode {
  return <TreeRowWords.Provider value={words}>{children}</TreeRowWords.Provider>;
}

export function useTreeRowWords(address: string | undefined): string | undefined {
  const held = useContext(TreeRowWords);
  return address === undefined ? undefined : held?.get(address);
}
