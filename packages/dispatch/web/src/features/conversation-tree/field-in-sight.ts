import { useEffect } from "react";

import { caretLine } from "../../lib/textarea-edit";
import { moveTheBox, nearestScroll, placingRoom, whatScrolls } from "../doc/readers-place";
import { movesTheReader } from "../doc/readers-scroll";
import { takesText } from "../shell/keymap";

type Span = Pick<DOMRect, "bottom" | "top">;

const HANDS = ["keydown", "touchmove", "wheel"] as const;

function room(): number {
  return window.visualViewport?.height ?? window.innerHeight;
}

function caretOf(field: HTMLElement): Span {
  const box = field.getBoundingClientRect();
  const line = field instanceof HTMLTextAreaElement ? caretLine(field) : undefined;
  if (line === undefined) return box;
  const height = line.bottom - line.top;
  const top = box.top + field.clientTop + line.top - field.scrollTop;
  const last = Math.max(box.top, box.bottom - field.clientTop - height);
  const at = Math.min(Math.max(top, box.top), last);
  return { bottom: at + height, top: at };
}

function sightOf(field: HTMLElement): Span {
  const port = placingRoom(field);
  const viewport = window.visualViewport;
  if (viewport == null) return port;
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
  useEffect(() => {
    if (tab === null) return;
    const viewport = window.visualViewport;
    let before = room();
    let frame = 0;
    let opened = false;
    let moved = false;
    const field = (): HTMLElement | null => {
      const focused = document.activeElement;
      return focused instanceof HTMLElement && tab.contains(focused) && takesText(focused)
        ? focused
        : null;
    };
    const show = () => {
      frame = 0;
      const writing = field();
      if (writing === null || moved) return;
      opened = true;
      const by = nearestScroll(caretOf(writing), sightOf(writing));
      const box = scrollerOf(writing);
      if (by !== 0 && box !== undefined) moveTheBox(box, by);
    };
    const resized = () => {
      const now = room();
      if (now > before) {
        window.cancelAnimationFrame(frame);
        frame = 0;
      } else if (now < before && frame === 0 && field() !== null) {
        frame = window.requestAnimationFrame(show);
      }
      before = now;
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
    const focused = (event: FocusEvent) => {
      if (!(event.target instanceof HTMLElement) || !takesText(event.target)) return;
      opened = false;
      moved = false;
    };
    window.addEventListener("resize", resized);
    viewport?.addEventListener("resize", resized);
    for (const type of HANDS) window.addEventListener(type, hand, { capture: true, passive: true });
    window.addEventListener("pointerdown", asked, { capture: true, passive: true });
    tab.addEventListener("focusin", focused);
    return () => {
      window.cancelAnimationFrame(frame);
      window.removeEventListener("resize", resized);
      viewport?.removeEventListener("resize", resized);
      for (const type of HANDS) window.removeEventListener(type, hand, true);
      window.removeEventListener("pointerdown", asked, true);
      tab.removeEventListener("focusin", focused);
    };
  }, [tab]);
}
