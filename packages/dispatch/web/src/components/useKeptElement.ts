import { useCallback, useState } from "react";

/**
 * An element that other parts are drawn into, held for as long as its owner is mounted. While a
 * Suspense boundary hides the owner, React takes each ref away; a holder that followed would
 * unmount what stands in the element, with the reader's words and focus.
 */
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
