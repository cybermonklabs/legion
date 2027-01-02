import { type RefObject, useEffect, useRef } from "react";
import { COMPACT_VIEWPORT_QUERY, useMediaQuery } from "../../hooks/useDialog";
import { putTheBoxAt } from "../../lib/readers-place";
import type { MarginTab } from "./useMarginItems";

export function cardInMargin(container: HTMLElement, id: string): HTMLElement | null {
  return container.querySelector<HTMLElement>(`[data-margin-item="${CSS.escape(id)}"]`);
}

export function isInMarginView(bounds: DOMRect, containerBounds: DOMRect): boolean {
  if (bounds.height > containerBounds.height) {
    return bounds.top <= containerBounds.top && bounds.bottom >= containerBounds.bottom;
  }
  return bounds.top >= containerBounds.top && bounds.bottom <= containerBounds.bottom;
}

export function scrollMarginTo(
  container: HTMLElement,
  bounds: DOMRect,
  containerBounds: DOMRect,
  padding = 0
): void {
  const top = bounds.top - containerBounds.top + container.scrollTop - padding;
  putTheBoxAt(container, Math.max(0, top));
}

const marginGestures = ["keydown", "touchstart", "wheel"] as const;

export const RELAYOUT_SETTLES_FRAMES = 3;

function keepCardInView(
  margin: RefObject<HTMLElement | null>,
  id: string,
  placed: RefObject<boolean>,
  onReaderTakeover: () => void
): () => void {
  const container = margin.current;
  if (container === null) {
    return () => {};
  }
  let frame: number | undefined;
  let appliedTop = container.scrollTop;
  let framesSinceRelayout = RELAYOUT_SETTLES_FRAMES;
  let countingFrame: number | undefined;
  const countFrame = () => {
    framesSinceRelayout += 1;
    countingFrame =
      framesSinceRelayout < RELAYOUT_SETTLES_FRAMES ? requestAnimationFrame(countFrame) : undefined;
  };
  const relaidOut = () => {
    framesSinceRelayout = 0;
    countingFrame ??= requestAnimationFrame(countFrame);
    schedule();
  };
  const observer = new MutationObserver(relaidOut);
  const stop = () => {
    observer.disconnect();
    container.removeEventListener("scroll", scrolled);
    container.ownerDocument.removeEventListener("pointerdown", pressed, true);
    for (const gesture of marginGestures) {
      container.removeEventListener(gesture, readerTookOver);
    }
    for (const pending of [frame, countingFrame]) {
      if (pending !== undefined) {
        cancelAnimationFrame(pending);
      }
    }
    frame = undefined;
    countingFrame = undefined;
  };
  const readerTookOver = () => {
    stop();
    onReaderTakeover();
  };
  const scrolled = () => {
    if (observer.takeRecords().length > 0) {
      relaidOut();
    }
    if (framesSinceRelayout < RELAYOUT_SETTLES_FRAMES) {
      appliedTop = container.scrollTop;
      return;
    }
    if (Math.abs(container.scrollTop - appliedTop) > 1) {
      readerTookOver();
    }
  };
  const pressed = (event: PointerEvent) => {
    const target = event.target;
    if (placed.current || (target instanceof Node && container.contains(target))) {
      readerTookOver();
    }
  };
  const attempt = () => {
    frame = undefined;
    const card = cardInMargin(container, id);
    if (card === null) {
      return;
    }
    const cardBounds = card.getBoundingClientRect();
    const containerBounds = container.getBoundingClientRect();
    if (isInMarginView(cardBounds, containerBounds)) {
      return;
    }
    scrollMarginTo(
      container,
      cardBounds,
      containerBounds,
      Math.max(0, (container.clientHeight - cardBounds.height) / 2)
    );
    appliedTop = container.scrollTop;
  };
  function schedule() {
    if (frame === undefined) {
      frame = requestAnimationFrame(attempt);
    }
  }
  observer.observe(container, {
    attributeFilter: ["class", "style"],
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  container.addEventListener("scroll", scrolled, { passive: true });
  container.ownerDocument.addEventListener("pointerdown", pressed, {
    capture: true,
    passive: true,
  });
  for (const gesture of marginGestures) {
    container.addEventListener(gesture, readerTookOver, { passive: true });
  }
  attempt();
  return stop;
}

interface CardHold {
  composerOpen: boolean;
  card: { itemId: string; key: string | number } | undefined;
  margin: RefObject<HTMLElement | null>;
  placed: RefObject<boolean>;
  sheetExpanded: boolean;
  tab: MarginTab;
}

export function useCardHold({
  composerOpen,
  card,
  margin,
  placed,
  sheetExpanded,
  tab,
}: CardHold): void {
  const released = useRef<string | number | undefined>(undefined);
  const isCompactViewport = useMediaQuery(COMPACT_VIEWPORT_QUERY);
  const itemId = card?.itemId;
  const key = card?.key;

  useEffect(() => {
    if (itemId === undefined || key === undefined) {
      released.current = undefined;
      return;
    }
    if (tab !== "comments" || released.current === key) {
      return;
    }
    if (isCompactViewport && !sheetExpanded) {
      return;
    }
    if (composerOpen) {
      released.current = key;
      return;
    }
    return keepCardInView(margin, itemId, placed, () => {
      released.current = key;
    });
  }, [composerOpen, isCompactViewport, itemId, key, margin, placed, sheetExpanded, tab]);
}
