import { createContext, type ReactNode, useContext } from "react";

/** The words of each row of the conversation tree a reader is looking at, by the row's address.
 *  A requirement and a check stand in no page of their own, so a reference to one is drawn with
 *  the row's own words; the tree the reader is in is where those words are already read. */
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
