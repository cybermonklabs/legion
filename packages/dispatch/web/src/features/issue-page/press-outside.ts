import type { RefObject } from "react";

/**
 * A `pointerdown` listener for the document that calls `close` when a press lands outside `box`:
 * on an element `box` does not hold, or on a target that is no node. It reads `box` at each
 * press, so it reads the element drawn there then. The header's actions menu and Add's menu close
 * on it (`IssueActionsMenu.tsx`, `IssueAddMenu.tsx`); each keeps its own Escape.
 */
export function closeOnPressOutside(
  box: RefObject<HTMLElement | null>,
  close: () => void
): (event: PointerEvent) => void {
  return (event) => {
    if (!(event.target instanceof Node) || box.current?.contains(event.target) !== true) {
      close();
    }
  };
}
