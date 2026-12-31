import { useEffect } from "react";

import { moveTheBox, scrollportTop, whatScrolls, whereTheReaderIs } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";

interface Kept {
  readonly anchor: Element;
  readonly offset: number;
  readonly top: number;
}

function topIn(panel: Element, anchor: Element): number {
  return anchor.getBoundingClientRect().top - panel.getBoundingClientRect().top;
}

function readersAnchor(panel: Element, plan: HTMLElement): Element {
  const edge = scrollportTop(whatScrolls(plan));
  for (const row of panel.querySelectorAll("[data-view-requirement]")) {
    if (row.getBoundingClientRect().bottom > edge) return row;
  }
  return plan;
}

function keepPlace(panel: Element, plan: HTMLElement): () => void {
  let kept: Kept | undefined;
  const offset = () => whereTheReaderIs(whatScrolls(plan));
  const note = (anchor: Element) => {
    kept = { anchor, offset: offset(), top: topIn(panel, anchor) };
  };
  const choose = () => {
    if (panel.getClientRects().length === 0) kept = undefined;
    else note(readersAnchor(panel, plan));
  };
  const settle = () => {
    if (theReaderIsScrolling()) return;
    if (kept === undefined || kept.anchor.getClientRects().length === 0) {
      choose();
      return;
    }
    const { anchor, top } = kept;
    if (kept.offset === offset()) moveTheBox(whatScrolls(plan), topIn(panel, anchor) - top);
    note(anchor);
  };
  const scrolled = () => {
    if (kept?.offset !== offset()) choose();
  };
  choose();
  const sizes = new ResizeObserver(settle);
  sizes.observe(panel);
  window.addEventListener("scroll", scrolled, { capture: true, passive: true });
  const release = watchTheReadersScroll((moved) => (moved ? choose() : settle()));
  return () => {
    sizes.disconnect();
    window.removeEventListener("scroll", scrolled, true);
    release();
  };
}

export function useKeepPlanPlace(plan: HTMLElement | null, wordsDrawn: boolean): void {
  useEffect(() => {
    const panel = plan?.parentElement;
    if (plan === null || panel == null || !wordsDrawn) return;
    return keepPlace(panel, plan);
  }, [plan, wordsDrawn]);
}
