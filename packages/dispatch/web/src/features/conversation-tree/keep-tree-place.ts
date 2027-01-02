import { useEffect } from "react";

import { moveTheBox, whereTheReaderIs } from "../../lib/readers-place";
import { rewatch, watchedIn } from "../../lib/viewport-watch";
import { scrollingAncestor } from "../issue-page/scroll-box";
import { useFieldInSight } from "./field-in-sight";

export function useKeepTreePlace(tab: HTMLElement | null): void {
  useFieldInSight(tab);
  useEffect(() => {
    if (tab === null) return;
    const scroller = scrollingAncestor(tab);
    const box = scroller ?? document.documentElement;
    const topOf = () =>
      tab.getClientRects().length === 0 ? undefined : tab.getBoundingClientRect().top;
    let kept = topOf();
    let keptScroll = whereTheReaderIs(scroller);
    const note = () => {
      kept = topOf();
      keptScroll = whereTheReaderIs(scroller);
    };
    let watched: ReadonlySet<Element> = new Set();
    const sizes = new ResizeObserver(() => {
      const now = watchedIn(tab, box);
      rewatch(sizes, watched, now);
      watched = now;
      const top = topOf();
      const drift = top === undefined || kept === undefined ? 0 : top - kept;
      if (Math.abs(drift) >= 0.5 && whereTheReaderIs(scroller) === keptScroll) {
        moveTheBox(scroller, drift);
      }
      note();
    });
    const now = watchedIn(tab, box);
    rewatch(sizes, watched, now);
    watched = now;
    const target = scroller ?? window;
    target.addEventListener("scroll", note, { passive: true });
    return () => {
      sizes.disconnect();
      target.removeEventListener("scroll", note);
    };
  }, [tab]);
}
