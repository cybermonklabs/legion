import { type RefObject, useLayoutEffect, useRef, useState } from "react";

import { CONTROL, NARROW_BELOW } from "./control-names";
import { armHandOff, pressMadeIn } from "./focus-place";

/** Whether the bar's laid-out width is below 640 px, and whether the read that last found it turn
 *  narrow found that narrowing this tab's reader's own act (`narrowedByReader`), by the test the
 *  agent workspace reads of a loss (`lossCaused` in `features/agent-view/workspace-focus.ts`): a
 *  press or a key of theirs still armed in the bar (`pressMadeIn`), as a key that folds a column
 *  beside the bar arms one there (`armBarFor`), or the window answering an actual viewport
 *  resize, as a window resized or a device turned gives one. A viewport other than the one the
 *  `resize` listener last answered is a resize whose event is still to come. From that event on,
 *  the resize lasts until the bar is laid out at the new size, which a new observation of the bar
 *  reports even where the bar kept its width: a narrowing after that is no longer the window's.
 *  A box that changed size alone proves nothing: a sidebar another tab stores, or a live update,
 *  narrows the bar at the same viewport. A bar with no layout (as in a test DOM) is not narrow. */
export function useNarrowBar(
  ref: RefObject<HTMLElement | null>
): readonly [boolean, RefObject<boolean>] {
  const [narrow, setNarrow] = useState(false);
  const narrowedByReader = useRef(false);
  useLayoutEffect(() => {
    const bar = ref.current;
    if (bar === null) return;
    let wasNarrow = false;
    // The viewport the `resize` listener last answered.
    let width = window.innerWidth;
    let height = window.innerHeight;
    // The resize being answered: its watch on the bar (`onResize`), until it ends.
    let resizing: ResizeObserver | null = null;
    const read = () => {
      const drawn = bar.getBoundingClientRect().width;
      const next = drawn > 0 && drawn < NARROW_BELOW;
      if (next === wasNarrow) return;
      wasNarrow = next;
      if (next) {
        narrowedByReader.current =
          pressMadeIn(bar) ||
          resizing !== null ||
          window.innerWidth !== width ||
          window.innerHeight !== height;
      }
      setNarrow(next);
    };
    const finishResize = () => {
      resizing?.disconnect();
      resizing = null;
    };
    const onResize = () => {
      if (window.innerWidth === width && window.innerHeight === height) return;
      width = window.innerWidth;
      height = window.innerHeight;
      finishResize();
      if (typeof ResizeObserver === "undefined") return;
      const watch = new ResizeObserver(() => {
        read();
        if (resizing === watch) finishResize();
      });
      resizing = watch;
      watch.observe(bar);
    };
    read();
    window.addEventListener("resize", onResize);
    const sizes = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(read);
    sizes?.observe(bar);
    return () => {
      window.removeEventListener("resize", onResize);
      finishResize();
      sizes?.disconnect();
    };
  }, [ref]);
  return [narrow, narrowedByReader];
}

/** Arms the bar's hand-off (`armHandOff`) at the bar that holds `focused`, for a key of the
 *  reader's that folds a column beside the bar while one of its controls holds the focus: the
 *  shell's Shift+S and Shift+M (`app.tsx`). The narrowing that key makes is then their own act
 *  (`useNarrowBar`), and the action it moves into **More** hands its focus there. A page's
 *  landing that answers the reader's own act on a bar's action arms it too, where the bar's first
 *  layout can still move that action into **More** (`PrioritiesPage`'s landing of the first Add):
 *  the action hands its focus there as well (`ControlRow`). A focus outside every bar arms
 *  nothing. */
export function armBarFor(focused: Element | null): void {
  const bar = focused?.closest(`[data-control="${CONTROL.controlRow}"]`) ?? null;
  if (focused !== null && bar !== null) armHandOff(focused, bar);
}
