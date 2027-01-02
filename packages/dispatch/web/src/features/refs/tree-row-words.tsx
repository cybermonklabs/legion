import {
  createContext,
  type ReactNode,
  useContext,
  useInsertionEffect,
  useLayoutEffect,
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

class HeldRows implements TreeRows {
  #words: ReadonlyMap<string, string>;
  #told = false;
  readonly #listeners = new Set<() => void>();

  constructor(words: ReadonlyMap<string, string>) {
    this.#words = words;
  }

  readonly holds: HoldsTreeRow = (address) => this.#words.has(address);

  readonly follow = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => {
      this.#listeners.delete(listener);
    };
  };

  hold(words: ReadonlyMap<string, string>): void {
    this.#words = words;
    this.#told = false;
  }

  tell(): void {
    if (this.#told) return;
    this.#told = true;
    for (const listener of this.#listeners) listener();
  }
}

export function TreeRowWordsHeld({
  children,
  words,
}: {
  readonly children: ReactNode;
  readonly words: ReadonlyMap<string, string>;
}): ReactNode {
  const [rows] = useState(() => new HeldRows(words));
  useInsertionEffect(() => {
    rows.hold(words);
  }, [rows, words]);
  useLayoutEffect(() => {
    rows.tell();
  });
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
