import { useMemo } from "react";

import { type KeyboardWrites, useKeyboardFrame } from "../../hooks/useKeyboardFit";
import { caretLine } from "../../lib/textarea-edit";
import { moveTheBox, nearestScroll, placingRoom, whatScrolls } from "../doc/readers-place";
import { movesTheReader } from "../doc/readers-scroll";

type Span = Pick<DOMRect, "bottom" | "top">;

const HANDS = ["keydown", "touchmove", "wheel"] as const;

function caretOf(field: HTMLTextAreaElement): Span {
  const box = field.getBoundingClientRect();
  const line = caretLine(field);
  if (line === undefined) return box;
  const height = line.bottom - line.top;
  const top = box.top + field.clientTop + line.top - field.scrollTop;
  const last = Math.max(box.top, box.bottom - field.clientTop - height);
  const at = Math.min(Math.max(top, box.top), last);
  return { bottom: at + height, top: at };
}

function sightOf(field: HTMLElement, viewport: VisualViewport): Span {
  const port = placingRoom(field);
  return {
    bottom: Math.min(port.bottom, viewport.offsetTop + viewport.height),
    top: Math.max(port.top, viewport.offsetTop),
  };
}

function scrollerOf(field: HTMLElement): HTMLElement | null | undefined {
  const box = whatScrolls(field);
  if (box !== null) return box;
  const page = document.documentElement;
  return page.scrollHeight > page.clientHeight ? null : undefined;
}

export function useFieldInSight(tab: HTMLElement | null): void {
  const ref = useMemo(() => ({ current: tab }), [tab]);
  useKeyboardFrame(ref, tab !== null, caretIntoSight);
}

function caretIntoSight(tab: HTMLElement, viewport: VisualViewport): KeyboardWrites {
  let before = viewport.height;
  let frame = 0;
  let opened = false;
  let moved = false;
  const field = (): HTMLTextAreaElement | null => {
    const focused = document.activeElement;
    return focused instanceof HTMLTextAreaElement && tab.contains(focused) ? focused : null;
  };
  const show = () => {
    frame = 0;
    const writing = field();
    if (writing === null || moved) return;
    opened = true;
    const by = nearestScroll(caretOf(writing), sightOf(writing, viewport));
    const box = scrollerOf(writing);
    if (by !== 0 && box !== undefined) moveTheBox(box, by);
  };
  const hand = (event: Event) => {
    if (opened && field() !== null && movesTheReader(event)) moved = true;
  };
  const asked = (event: Event) => {
    const writing = field();
    if (writing !== null && event.target instanceof Node && writing.contains(event.target)) {
      opened = false;
      moved = false;
    }
  };
  for (const type of HANDS) window.addEventListener(type, hand, { capture: true, passive: true });
  window.addEventListener("pointerdown", asked, { capture: true, passive: true });
  return {
    clear: () => {
      window.cancelAnimationFrame(frame);
      frame = 0;
      for (const type of HANDS) window.removeEventListener(type, hand, true);
      window.removeEventListener("pointerdown", asked, true);
    },
    write: (typing, event) => {
      if (event?.type === "focusin") {
        opened = false;
        moved = false;
      }
      const now = viewport.height;
      if (now > before) {
        window.cancelAnimationFrame(frame);
        frame = 0;
      } else if (now < before && frame === 0 && typing) {
        frame = window.requestAnimationFrame(show);
      }
      before = now;
    },
  };
}
