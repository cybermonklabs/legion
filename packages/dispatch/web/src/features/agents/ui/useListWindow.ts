import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import { AnchoringHold } from "../../../lib/native-anchoring";
import { type MeasuredHeights, rowWindow, withMeasuredHeights } from "../../delivery/lib/rowWindow";
import { AGENT_LIST_ITEM_SELECTOR } from "../keyboard";

/** How tall a row nothing has measured is taken to be: a collapsed row at `md`. It gives the
 *  list a scrollbar before a row is drawn and decides how many rows the first paint draws;
 *  every drawn row then replaces it with what it measured. */
const ROW_ESTIMATE_PX = 44;

/** What the page draws its list from: which items, where each sits, and how tall the list is. */
interface ListWindow {
  containerRef: RefObject<HTMLUListElement | null>;
  /** Every item the list draws, as indices into the keys it was given, ascending. */
  drawn: readonly number[];
  /** Where each item starts, in pixels from the list's own top. */
  tops: readonly number[];
  /** The whole list's height, drawn items and undrawn alike. */
  height: number;
}

function useWindowPlaceAfterShrink(height: number): void {
  const [anchoring] = useState(() => new AnchoringHold());
  const heightBefore = useRef(height);
  useLayoutEffect(() => {
    if (height < heightBefore.current) {
      anchoring.hold(document.documentElement);
      anchoring.releaseAfterRendering();
    }
    heightBefore.current = height;
  }, [anchoring, height]);
  useEffect(() => () => anchoring.release(), [anchoring]);
}

/**
 * The window over `keys` (`features/delivery/lib/rowWindow.ts`), measured as it is drawn, with
 * `kept` the items drawn wherever they have scrolled to.
 *
 * The page scrolls in the document rather than in a box of its own, so what the window reads is
 * the list's own top edge against the viewport: everything above the list has scrolled past when
 * that edge is negative. The scroll listener is a capturing one, which hears an ancestor box
 * scroll as well as the document. Every drawn item is measured after each render, and a
 * `ResizeObserver` catches a height that changes with no render of the page's - a conversation
 * arriving inside an open row - with a height that has not changed costing no render.
 */
export function useListWindow(keys: readonly string[], kept: ReadonlySet<string>): ListWindow {
  const containerRef = useRef<HTMLUListElement>(null);
  const [view, setView] = useState(() => ({ scrollTop: 0, viewportHeight: window.innerHeight }));
  const [measured, setMeasured] = useState<MeasuredHeights>(() => new Map());
  /** Every item the list has drawn, each carrying the key its height is cached under. Queried
   *  once per render and handed to both the measuring and the observer, rather than twice. */
  const drawnItems = useCallback(
    (): readonly HTMLElement[] => [
      ...(containerRef.current?.querySelectorAll<HTMLElement>(AGENT_LIST_ITEM_SELECTOR) ?? []),
    ],
    []
  );
  const measure = useCallback((items: readonly HTMLElement[]) => {
    const heights = items.flatMap((item) => {
      const key = item.dataset.rowKey;
      return key === undefined ? [] : [[key, item.getBoundingClientRect().height] as const];
    });
    setMeasured((held) => withMeasuredHeights(held, heights));
  }, []);
  // An arrow rather than `measure` itself: `ResizeObserver` hands its callback the entries that
  // changed as its first argument, and the list measures every drawn item rather than those.
  const [observer] = useState(() =>
    typeof ResizeObserver === "undefined" ? null : new ResizeObserver(() => measure(drawnItems()))
  );
  const readView = useCallback(() => {
    const top = containerRef.current?.getBoundingClientRect().top ?? 0;
    setView((held) => {
      const next = { scrollTop: Math.max(0, -top), viewportHeight: window.innerHeight };
      return held.scrollTop === next.scrollTop && held.viewportHeight === next.viewportHeight
        ? held
        : next;
    });
  }, []);
  useEffect(() => {
    readView();
    window.addEventListener("scroll", readView, { capture: true, passive: true });
    window.addEventListener("resize", readView);
    return () => {
      window.removeEventListener("scroll", readView, { capture: true });
      window.removeEventListener("resize", readView);
    };
  }, [readView]);
  /** The items the observer is watching. Each render moves it to the items drawn now - what
   *  left is unobserved, what arrived is observed - rather than disconnecting it and arming it
   *  again over every one: `observe` delivers an entry for each newly observed element, so
   *  re-observing them all would measure the whole list a second time after every render. */
  const observed = useRef<readonly HTMLElement[]>([]);
  // After every render, because every render can change what is drawn and how tall it is.
  useLayoutEffect(() => {
    const items = drawnItems();
    measure(items);
    if (observer === null) return;
    const drawn = new Set(items);
    for (const item of observed.current) {
      if (!drawn.has(item)) observer.unobserve(item);
    }
    const held = new Set(observed.current);
    for (const item of items) {
      if (!held.has(item)) observer.observe(item);
    }
    observed.current = items;
  });
  // The observer belongs to the list rather than to a render, and goes once, with the list.
  useEffect(() => () => observer?.disconnect(), [observer]);
  const list = rowWindow({
    estimate: ROW_ESTIMATE_PX,
    kept,
    keys,
    measured,
    scrollTop: view.scrollTop,
    viewportHeight: view.viewportHeight,
  });
  useWindowPlaceAfterShrink(list.height);
  return { containerRef, drawn: list.drawn, height: list.height, tops: list.tops };
}
