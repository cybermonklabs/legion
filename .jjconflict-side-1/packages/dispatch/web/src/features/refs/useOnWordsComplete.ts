import { type RefObject, useLayoutEffect } from "react";
import { flushSync } from "react-dom";

/** Whether the words in `element` stand as they will be shown: some are drawn, and neither the
 *  element nor anything in it is still formatting or the literal text drawn while the text parses
 *  (`data-markdown-source`), which the formatting replaces before it says it is no longer
 *  pending. */
function wordsComplete(element: HTMLElement): boolean {
  return (
    element.textContent !== "" &&
    !element.hasAttribute("data-markdown-pending") &&
    element.querySelector("[data-markdown-pending], [data-markdown-source]") === null
  );
}

/** Calls `onComplete` once the words in `element` stand complete, where they did not when its
 *  layout effects ran: an element complete by then, or an undefined `onComplete`, asks for
 *  nothing. The call is a commit of its own in the mutation's microtask, so what the owner builds
 *  again stands before the browser paints, and no frame shows the complete words in the element
 *  drawn without them. */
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
