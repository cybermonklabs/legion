import { type RefObject, useLayoutEffect } from "react";
import { flushSync } from "react-dom";

function wordsComplete(element: HTMLElement): boolean {
  return (
    element.textContent !== "" &&
    !element.hasAttribute("data-markdown-pending") &&
    element.querySelector("[data-markdown-pending], [data-markdown-source]") === null
  );
}

export function useOnWordsComplete(
  element: RefObject<HTMLElement | null>,
  onComplete: (() => void) | undefined
): void {
  useLayoutEffect(() => {
    const drawn = element.current;
    if (onComplete === undefined || drawn === null || wordsComplete(drawn)) return;
    const watch = new MutationObserver(() => {
      if (!wordsComplete(drawn)) return;
      watch.disconnect();
      flushSync(onComplete);
    });
    watch.observe(drawn, {
      attributeFilter: ["data-markdown-pending"],
      characterData: true,
      childList: true,
      subtree: true,
    });
    return () => watch.disconnect();
  }, [element, onComplete]);
}
