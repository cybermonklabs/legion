import { useEffect } from "react";

import { moveTheBox } from "../doc/readers-place";
import { scrollingAncestor } from "../issue-page/scroll-box";
import { rewatch, watchedIn } from "../shell/ViewportAnchor";

export function useKeepTreePlace(tab: HTMLElement | null): void {
  useEffect(() => {
    if (tab === null) return;
    const scroller = scrollingAncestor(tab);
    const box = scroller ?? document.documentElement;
    let kept = tab.getBoundingClientRect().top;
    const note = () => {
      kept = tab.getBoundingClientRect().top;
    };
    let watched: ReadonlySet<Element> = new Set();
    const sizes = new ResizeObserver(() => {
      const now = watchedIn(tab, box);
      rewatch(sizes, watched, now);
      watched = now;
      const drift = tab.getBoundingClientRect().top - kept;
      if (Math.abs(drift) >= 0.5) moveTheBox(scroller, drift);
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
