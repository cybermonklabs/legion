import { type RefObject, useLayoutEffect, useRef, useState } from "react";

import { CONTROL, NARROW_BELOW } from "./control-names";
import { armHandOff, pressMadeIn } from "./focus-place";

/** Reports widths below NARROW_BELOW and whether an armed bar press or a viewport resize caused
 *  the narrowing, where a box resize alone grants no permission. It tells a viewport resize from a
 *  box resize as `lossCaused` in `features/agent-view/workspace-focus.ts` does, under the rule of
 *  `components/focus-place.ts`. */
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

/** Arms the containing bar before a reader-owned column fold or initial action landing can move
 *  its focused control into More (`ControlRow`'s doc). Focus outside a bar arms nothing under
 *  `components/focus-place.ts`'s rule. */
export function armBarFor(focused: Element | null): void {
  const bar = focused?.closest(`[data-control="${CONTROL.controlRow}"]`) ?? null;
  if (focused !== null && bar !== null) armHandOff(focused, bar);
}
