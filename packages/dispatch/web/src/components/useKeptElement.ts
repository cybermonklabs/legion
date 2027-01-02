import { useCallback, useState } from "react";

export function useKeptElement<E extends HTMLElement>(): readonly [
  E | null,
  (element: E | null) => void,
] {
  const [kept, setKept] = useState<E | null>(null);
  const hold = useCallback((element: E | null) => {
    if (element !== null) setKept(element);
  }, []);
  return [kept, hold];
}
