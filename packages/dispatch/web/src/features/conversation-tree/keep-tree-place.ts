import { useEffect } from "react";

import { moveTheBox, whereTheReaderIs } from "../doc/readers-place";
import { scrollingAncestor } from "../issue-page/scroll-box";
import { rewatch, watchedIn } from "../shell/ViewportAnchor";

/** Holds the tab where the reader sees it while the parts around it change their size. A scroll
    that came before the size change, and whose scroll event has not yet come, moved the tab
    itself: it is the reader's or the page's own move, so it stands. */
export function useKeepTreePlace(tab: HTMLElement | null): void {
  useEffect(() => {
    if (tab === null) return;
    const scroller = scrollingAncestor(tab);
    const box = scroller ?? document.documentElement;
    let kept = tab.getBoundingClientRect().top;
    let keptScroll = whereTheReaderIs(scroller);
    const note = () => {
      kept = tab.getBoundingClientRect().top;
      keptScroll = whereTheReaderIs(scroller);
    };
    let watched: ReadonlySet<Element> = new Set();
    const sizes = new ResizeObserver(() => {
      const now = watchedIn(tab, box);
      rewatch(sizes, watched, now);
      watched = now;
      const drift = tab.getBoundingClientRect().top - kept;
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
