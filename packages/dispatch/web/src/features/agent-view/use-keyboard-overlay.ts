import type { RefObject } from "react";
import { PHONE_VIEWPORT_QUERY } from "../../hooks/useDialog";
import {
  KEYBOARD_MIN_HEIGHT,
  type KeyboardWrites,
  unmagnifiedHeight,
  useKeyboardFrame,
} from "../../hooks/useKeyboardFit";
import { putTheBoxAt } from "../../lib/readers-place";
import { atLiveEnd, restoreKeyboardLiveEnd } from "./use-live-follow";

export const KEYBOARD_VIEW_CLASSES =
  "group/live data-[keyboard=up]:fixed data-[keyboard=up]:inset-x-0 data-[keyboard=up]:px-6 data-[keyboard=up]:py-2";

export const HIDDEN_WITH_KEYBOARD = "group-data-[keyboard=up]/live:hidden";

export const BOX_LIMIT_WITH_KEYBOARD = "group-data-[keyboard=up]/live:[--growing-limit:6rem]";

export function useKeyboardOverlay(ref: RefObject<HTMLElement | null>, enabled: boolean): void {
  useKeyboardFrame(ref, enabled, layOverVisualViewport);
}

function layOverVisualViewport(element: HTMLElement, viewport: VisualViewport): KeyboardWrites {
  const phone = window.matchMedia(PHONE_VIEWPORT_QUERY);
  const tallest = new Map<number, number>();
  let shown = false;
  let kept: { atEnd: boolean; top: number } | null = null;
  const clear = () => {
    delete element.dataset.keyboard;
    element.style.removeProperty("top");
    element.style.removeProperty("height");
  };
  return {
    clear,
    write: (typing, event) => {
      const thread = element.querySelector<HTMLElement>("[data-live-thread]");
      if (event?.type === "focusin" && !shown && thread !== null) {
        kept = { atEnd: atLiveEnd(thread), top: thread.scrollTop };
      }
      const height = Math.max(tallest.get(window.innerWidth) ?? 0, window.innerHeight);
      tallest.set(window.innerWidth, height);
      const up =
        phone.matches && typing && unmagnifiedHeight(viewport) <= height - KEYBOARD_MIN_HEIGHT;
      if (up) {
        element.dataset.keyboard = "up";
        element.style.top = `${viewport.offsetTop}px`;
        element.style.height = `${viewport.height}px`;
        if (!shown && thread !== null && kept !== null) {
          if (kept.atEnd) restoreKeyboardLiveEnd(thread);
          else putTheBoxAt(thread, kept.top);
        }
      } else {
        clear();
        if (shown) kept = null;
      }
      shown = up;
    },
  };
}
