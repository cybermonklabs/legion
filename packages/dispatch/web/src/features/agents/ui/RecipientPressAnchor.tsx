import { type ReactNode, useCallback, useLayoutEffect, useRef } from "react";

import { moveTheBox, watchSizesAround } from "../../../lib/readers-place";
import { AGENT_ROW_SELECTOR } from "../keyboard";

interface RecipientPress {
  readonly end: () => void;
  readonly keepPlace: () => void;
}

function pressOf(
  checkbox: Element,
  row: HTMLElement,
  { pointerId, pointerType }: PointerEvent
): RecipientPress {
  const press = new AbortController();
  const { signal } = press;
  const end = () => press.abort();
  let stood = row.getBoundingClientRect().top;
  const keepPlace = () => {
    if (signal.aborted) return;
    if (row.contains(checkbox) && checkbox.getClientRects().length > 0) {
      moveTheBox(null, row.getBoundingClientRect().top - stood);
    } else end();
  };
  const pointerEnded = (release: PointerEvent) => {
    if (release.pointerId === pointerId) end();
  };
  signal.addEventListener("abort", watchSizesAround(row, null, keepPlace));
  window.addEventListener(
    "scroll",
    () => {
      stood = row.getBoundingClientRect().top;
    },
    { passive: true, signal }
  );
  window.addEventListener("pointerup", pointerEnded, { capture: true, signal });
  window.addEventListener("pointercancel", pointerEnded, { capture: true, signal });
  window.addEventListener("blur", end, { signal });
  if (pointerType === "mouse") {
    // Pointerup waits for the last mouse button to lift.
    window.addEventListener(
      "mouseup",
      (release) => {
        if (release.button === 0) end();
      },
      { capture: true, signal }
    );
  }
  return { end, keepPlace };
}

export function RecipientPressAnchor({ children }: { children: ReactNode }): ReactNode {
  const press = useRef<RecipientPress | null>(null);
  useLayoutEffect(() => press.current?.keepPlace());
  const listRef = useCallback((list: HTMLDivElement) => {
    const pointerDown = (event: PointerEvent) => {
      if (!event.isPrimary || event.button !== 0) return;
      press.current?.end();
      press.current = null;
      if (!(event.target instanceof Element)) return;
      const checkbox = event.target.closest("[data-agent-select]");
      const row = checkbox?.closest<HTMLElement>(AGENT_ROW_SELECTOR);
      if (checkbox && row) press.current = pressOf(checkbox, row, event);
    };
    list.addEventListener("pointerdown", pointerDown, true);
    return () => {
      list.removeEventListener("pointerdown", pointerDown, true);
      press.current?.end();
      press.current = null;
    };
  }, []);
  return (
    <div data-agents-list="" ref={listRef}>
      {children}
    </div>
  );
}
