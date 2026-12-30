import {
  createContext,
  type ReactNode,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

export type HoldsTreeRow = (address: string) => boolean;

interface TreeRows {
  readonly holds: HoldsTreeRow;
  readonly follow: (listener: () => void) => () => void;
}

interface RowsAsked {
  readonly rows: TreeRows | undefined;
  readonly holds: HoldsTreeRow | undefined;
  readonly outdated: () => boolean;
}

const TreeRowWords = createContext<ReadonlyMap<string, string> | undefined>(undefined);
const TreeRowsHeld = createContext<TreeRows | undefined>(undefined);

function askedOf(rows: TreeRows | undefined): RowsAsked {
  const answers = new Map<string, boolean>();
  return {
    rows,
    holds:
      rows === undefined
        ? undefined
        : (address) => {
            const held = rows.holds(address);
            answers.set(address, held);
            return held;
          },
    outdated: () => [...answers].some(([address, held]) => rows?.holds(address) !== held),
  };
}

export function TreeRowWordsHeld({
  children,
  words,
}: {
  readonly children: ReactNode;
  readonly words: ReadonlyMap<string, string>;
}): ReactNode {
  const now = useRef(words);
  now.current = words;
  const listeners = useRef(new Set<() => void>());
  const [rows] = useState<TreeRows>(() => ({
    holds: (address) => now.current.has(address),
    follow: (listener) => {
      listeners.current.add(listener);
      return () => {
        listeners.current.delete(listener);
      };
    },
  }));
  // biome-ignore lint/correctness/useExhaustiveDependencies: `words` is the trigger: each commit of other rows tells the texts that cite them, which read the rows from a ref
  useLayoutEffect(() => {
    for (const listener of listeners.current) listener();
  }, [words]);
  return (
    <TreeRowsHeld.Provider value={rows}>
      <TreeRowWords.Provider value={words}>{children}</TreeRowWords.Provider>
    </TreeRowsHeld.Provider>
  );
}

export function useTreeRowWords(address: string | undefined): string | undefined {
  const held = useContext(TreeRowWords);
  return address === undefined ? undefined : held?.get(address);
}

export function useHoldsTreeRow(): HoldsTreeRow | undefined {
  const rows = useContext(TreeRowsHeld);
  const [asked, setAsked] = useState(() => askedOf(rows));
  useLayoutEffect(() => {
    const read = () => {
      setAsked((last) => (last.rows !== rows || last.outdated() ? askedOf(rows) : last));
    };
    read();
    return rows?.follow(read);
  }, [rows]);
  return asked.holds;
}
