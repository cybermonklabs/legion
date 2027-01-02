import type { RefObject } from "react";

import { abortOnReaderAct, focusForFollowing } from "../../../components/reader-acts";
import { focusOnDocument } from "../../../lib/roving";
import { bringOnScreen } from "../identity-block";

function holdOnScreen(row: HTMLElement): AbortController {
  const hold = abortOnReaderAct();
  if (typeof ResizeObserver === "undefined") return hold;
  const grown = new ResizeObserver(() => {
    if (row.contains(document.activeElement)) bringOnScreen(row);
    else hold.abort();
  });
  grown.observe(document.body);
  hold.signal.addEventListener("abort", () => grown.disconnect());
  return hold;
}

export function landOnRow(
  row: HTMLElement,
  held: RefObject<AbortController | undefined>,
  acts?: AbortSignal
): AbortController {
  const landing = abortOnReaderAct();
  if (acts?.aborted === true) {
    landing.abort();
    return landing;
  }
  held.current?.abort();
  held.current = landing;
  acts?.addEventListener("abort", () => landing.abort(), { once: true, signal: landing.signal });
  const from = document.activeElement;
  const frame = requestAnimationFrame(() => {
    landing.abort();
    if (!row.isConnected) return;
    const now = document.activeElement;
    if (now !== from && !focusOnDocument() && now?.contains(row) !== true) return;
    focusForFollowing(acts, row, { preventScroll: true });
    if (acts?.aborted === true || !row.contains(document.activeElement)) return;
    bringOnScreen(row);
    held.current?.abort();
    held.current = holdOnScreen(row);
  });
  landing.signal.addEventListener("abort", () => cancelAnimationFrame(frame));
  return landing;
}
