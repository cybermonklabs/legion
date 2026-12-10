import { MouseSensor, TouchSensor, useSensor, useSensors } from "@dnd-kit/core";
import { type RefObject, useCallback, useEffect, useRef } from "react";

/** The sensors a card of the board and a row of the Issues list are dragged with. Mouse and touch
 *  are separate sensors on purpose: a pointer sensor would also see a finger's first pointermove
 *  and lift the item for an instant before the browser's pan cancels it. A mouse lifts after
 *  8 px, so a plain click still follows a link; a finger after 150 ms within 5 px, so a swipe
 *  still scrolls. */
export function useDragSensors() {
  return useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 5 } })
  );
}

/**
 * Cancels the click that trails a drop inside `root`, and answers the call that marks a gesture's
 * click as the drag's. dnd-kit stops that click before React sees it, which is enough for a
 * button but not for a link: the browser's own navigation still runs. The lift and the drop
 * mark it, rather than a window of milliseconds after the drop: the browser fires the click in
 * the gesture that was dropped, however long a busy main thread takes to deliver it, and a window
 * that has lapsed by then lets the drop navigate. The mark is spent by the first click after it,
 * and the press that begins the next gesture - of a pointer or of a key, since `o` and Enter open
 * the focused item by clicking its link - drops it, so a drop that draws no click of its own (a
 * touch drag, a drag the browser cancels) never swallows a later one. Only a click inside `root`
 * is cancelled: a link elsewhere on the page keeps working meanwhile.
 */
export function useDropClickGuard(root: RefObject<Element | null>): () => void {
  const marked = useRef(false);
  useEffect(() => {
    // `capture: true` on `window` is load-bearing, not decoration: the keymap listens for keys on
    // window's bubble phase (`shell/KeymapProvider.tsx`), and `o` and Enter open the focused item
    // by clicking its link, so this has to have dropped the mark before that key is acted on. In
    // the bubble phase it would run after the click it is meant to let through.
    const forget = () => {
      marked.current = false;
    };
    const cancel = (event: MouseEvent) => {
      if (!marked.current) return;
      marked.current = false;
      if (event.target instanceof Node && root.current?.contains(event.target)) {
        event.preventDefault();
      }
    };
    window.addEventListener("keydown", forget, { capture: true });
    window.addEventListener("pointerdown", forget, { capture: true });
    window.addEventListener("click", cancel, { capture: true });
    return () => {
      window.removeEventListener("keydown", forget, { capture: true });
      window.removeEventListener("pointerdown", forget, { capture: true });
      window.removeEventListener("click", cancel, { capture: true });
    };
  }, [root]);
  return useCallback(() => {
    marked.current = true;
  }, []);
}
