import { type Dispatch, type SetStateAction, useCallback, useEffect, useState } from "react";

export interface MarkedKeys {
  readonly marked: ReadonlySet<string>;
  readonly onMark: (key: string) => void;
  readonly setMarked: Dispatch<SetStateAction<ReadonlySet<string>>>;
}

export function useMarkedKeys(listedKeys: string | undefined): MarkedKeys {
  const [marked, setMarked] = useState<ReadonlySet<string>>(() => new Set());
  const onMark = useCallback((key: string) => {
    setMarked((current) => {
      const next = new Set(current);
      if (next.has(key)) {
        next.delete(key);
      } else {
        next.add(key);
      }
      return next;
    });
  }, []);
  useEffect(() => {
    if (listedKeys === undefined) return;
    const listed = new Set(listedKeys === "" ? [] : listedKeys.split(" "));
    setMarked((current) =>
      [...current].every((key) => listed.has(key))
        ? current
        : new Set([...current].filter((key) => listed.has(key)))
    );
  }, [listedKeys]);
  return { marked, onMark, setMarked };
}
