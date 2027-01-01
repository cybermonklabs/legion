import type { RefObject } from "react";

import { abortOnReaderAct } from "../../../components/reader-acts";
import { moveTheScroll } from "../../../lib/readers-place";

const CELL_WORDS = "[data-spec-cell-words]";

export function holdWhereItStands(
  item: HTMLElement,
  held: RefObject<AbortController | undefined>
): (() => void) | undefined {
  held.current?.abort();
  const hold = abortOnReaderAct();
  held.current = hold;
  if (typeof ResizeObserver === "undefined") return undefined;
  const seen = item.querySelector<HTMLElement>(CELL_WORDS) ?? item;
  let stood = seen.getBoundingClientRect().top;
  const page = document.documentElement.style;
  const anchoring = page.overflowAnchor;
  page.overflowAnchor = "none";
  const grown = new ResizeObserver(() => {
    if (!item.contains(document.activeElement)) {
      hold.abort();
      return;
    }
    const moved = seen.getBoundingClientRect().top - stood;
    if (moved === 0) return;
    moveTheScroll(item, moved);
  });
  grown.observe(document.body);
  hold.signal.addEventListener("abort", () => {
    grown.disconnect();
    page.overflowAnchor = anchoring;
  });
  return () => {
    if (!hold.signal.aborted && item.contains(document.activeElement)) {
      stood = seen.getBoundingClientRect().top;
    }
  };
}
