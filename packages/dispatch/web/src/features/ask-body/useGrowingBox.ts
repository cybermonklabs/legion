import { useLayoutEffect, useState } from "react";

const EASE_MS = 160;

/** A box around one element whose height follows that element's smoothly while growing is true.
 *  When growing begins, the box takes as its least height its own height then, or floorSource's
 *  where that is taller (the text the box's words replace, drawn elsewhere), so words that
 *  replace a longer text do not pull what is below up; the least height holds only once the box
 *  draws something. When growing ends, the box eases to its element's own height and then lets
 *  layout size it again. */
export function useGrowingBox(
  growing: boolean,
  floorSource?: Element | null
): (element: HTMLElement | null) => void {
  const [box, setBox] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => {
    if (box === null) return undefined;
    const reduced = window.matchMedia?.("(prefers-reduced-motion: reduce)").matches === true;
    const inner = box.firstElementChild;
    const innerHeight = (): number => inner?.getBoundingClientRect().height ?? 0;
    if (!growing) {
      if (box.style.height === "") return undefined;
      const free = (): void => {
        box.style.removeProperty("height");
        box.style.removeProperty("overflow");
        box.style.removeProperty("transition");
      };
      if (reduced) {
        free();
        return undefined;
      }
      box.style.height = `${innerHeight()}px`;
      const freed = window.setTimeout(free, EASE_MS + 40);
      return () => window.clearTimeout(freed);
    }
    const floor = Math.max(
      box.getBoundingClientRect().height,
      floorSource?.getBoundingClientRect().height ?? 0
    );
    box.style.overflow = "clip";
    if (!reduced) box.style.transition = `height ${EASE_MS}ms ease-out`;
    const follow = (): void => {
      const height = innerHeight();
      if (height === 0) {
        box.style.removeProperty("height");
      } else {
        box.style.height = `${Math.max(floor, height)}px`;
      }
    };
    follow();
    const watch = new ResizeObserver(follow);
    if (inner !== null) watch.observe(inner);
    return () => watch.disconnect();
  }, [box, growing, floorSource]);
  return setBox;
}
