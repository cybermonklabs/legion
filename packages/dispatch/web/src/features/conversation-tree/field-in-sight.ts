import { useMemo } from "react";

import {
  KEYBOARD_MIN_HEIGHT,
  type KeyboardWrites,
  unmagnifiedHeight,
  useKeyboardFrame,
} from "../../hooks/useKeyboardFit";
import { moveTheBox, nearestScroll, placingRoom, whatScrolls } from "../../lib/readers-place";
import {
  movesTheReader,
  theReaderIsScrolling,
  watchTheReadersScroll,
} from "../../lib/readers-scroll";
import { caretLine } from "../../lib/textarea-edit";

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

function coveredOf(viewport: VisualViewport): number {
  return Math.max(
    0,
    Math.ceil(document.documentElement.clientHeight - unmagnifiedHeight(viewport))
  );
}

export function useFieldInSight(tab: HTMLElement | null): void {
  const ref = useMemo(() => ({ current: tab }), [tab]);
  useKeyboardFrame(ref, tab !== null, caretIntoSight);
}

function caretIntoSight(tab: HTMLElement, viewport: VisualViewport): KeyboardWrites {
  let base = unmagnifiedHeight(viewport);
  let wide = window.innerWidth;
  let before = base;
  let frame = 0;
  let room = 0;
  let handing = false;
  let moved = false;
  let waiting = false;
  let settling = false;
  const field = (): HTMLTextAreaElement | null => {
    const focused = document.activeElement;
    return focused instanceof HTMLTextAreaElement && tab.contains(focused) ? focused : null;
  };
  const up = () => base - unmagnifiedHeight(viewport) >= KEYBOARD_MIN_HEIGHT;
  const giveRoom = (next: number) => {
    if (next === room) return;
    room = next;
    if (room === 0) tab.style.removeProperty("padding-bottom");
    else tab.style.paddingBottom = `${room}px`;
  };
  const show = () => {
    frame = 0;
    const writing = field();
    if (writing === null || !up()) return;
    const box = scrollerOf(writing);
    if (box === undefined) return;
    giveRoom(coveredOf(viewport));
    if (moved) return;
    if (theReaderIsScrolling()) {
      waiting = true;
      return;
    }
    moveTheBox(box, nearestScroll(caretOf(writing), sightOf(writing, viewport)));
  };
  const look = () => {
    if (frame === 0) frame = window.requestAnimationFrame(show);
  };
  const fresh = () => {
    handing = false;
    moved = false;
    waiting = false;
    settling = true;
  };
  const hand = (event: Event) => {
    if (field() === null) return;
    if (event.type === "keydown") settling = false;
    if (movesTheReader(event)) handing = true;
  };
  const sizes = new ResizeObserver(() => {
    if (settling && up()) look();
  });
  sizes.observe(tab);
  const asked = (event: Event) => {
    const writing = field();
    if (writing !== null && event.target instanceof Node && writing.contains(event.target)) fresh();
  };
  const stop = watchTheReadersScroll((scrolled) => {
    if (field() === null) return;
    if (scrolled && handing) moved = true;
    else if (waiting) look();
    handing = false;
    waiting = false;
  });
  for (const type of HANDS) window.addEventListener(type, hand, { capture: true, passive: true });
  window.addEventListener("pointerdown", asked, { capture: true, passive: true });
  return {
    clear: () => {
      window.cancelAnimationFrame(frame);
      frame = 0;
      stop();
      sizes.disconnect();
      for (const type of HANDS) window.removeEventListener(type, hand, true);
      window.removeEventListener("pointerdown", asked, true);
      giveRoom(0);
    },
    write: (typing, event) => {
      const now = unmagnifiedHeight(viewport);
      if (window.innerWidth !== wide) {
        wide = window.innerWidth;
        base = now;
      }
      if (event?.type === "focusin") {
        fresh();
        if (!up()) base = now;
      }
      base = Math.max(base, now);
      if (!up()) {
        window.cancelAnimationFrame(frame);
        frame = 0;
        giveRoom(0);
      } else if (
        typing &&
        (now < before || event?.type === "scroll" || event?.type === "focusin")
      ) {
        look();
      }
      before = now;
    },
  };
}
