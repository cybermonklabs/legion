import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef } from "react";

import { causedByReader, focusLost, inSightNow, outOfSight } from "./focus-place";

function focusFirst(candidates: Iterable<HTMLElement | null>): boolean {
  for (const candidate of candidates) {
    candidate?.focus({ preventScroll: true });
    if (candidate !== null && document.activeElement === candidate) return true;
  }
  return false;
}

export function usePanelFocusReturn<Panel extends HTMLElement = HTMLElement>(
  rowAttribute?: string
): RefObject<Panel | null> {
  const panel = useRef<Panel>(null);
  const held = useRef<Element | null>(null);
  const heldRow = useRef<string | null>(null);
  const from = useRef<HTMLElement | null>(null);
  const forget = useCallback(() => {
    held.current = null;
    heldRow.current = null;
    from.current = null;
  }, []);
  useEffect(() => {
    const inPanel = (target: EventTarget | null): target is Element =>
      target instanceof Element && panel.current?.contains(target) === true;
    let press: "panel" | "elsewhere" | null = null;
    const focused = (event: FocusEvent) => {
      const { relatedTarget, target } = event;
      if (press === "panel" || !inPanel(target)) {
        forget();
        return;
      }
      if (held.current === null) {
        from.current = relatedTarget instanceof HTMLElement ? relatedTarget : null;
      }
      held.current = target;
      heldRow.current =
        rowAttribute === undefined
          ? null
          : (target.closest(`[${rowAttribute}]`)?.getAttribute(rowAttribute) ?? null);
    };
    const pressed = (event: PointerEvent) => {
      press = inPanel(event.target) ? "panel" : "elsewhere";
    };
    const clicked = () => {
      const ended = press;
      setTimeout(() => {
        press = null;
        if (ended === "elsewhere" && !inPanel(document.activeElement)) forget();
      });
    };
    const endPress = () => {
      press = null;
    };
    document.addEventListener("focusin", focused, true);
    document.addEventListener("pointerdown", pressed, true);
    document.addEventListener("click", clicked, true);
    document.addEventListener("pointercancel", endPress, true);
    document.addEventListener("keydown", endPress, true);
    return () => {
      document.removeEventListener("focusin", focused, true);
      document.removeEventListener("pointerdown", pressed, true);
      document.removeEventListener("click", clicked, true);
      document.removeEventListener("pointercancel", endPress, true);
      document.removeEventListener("keydown", endPress, true);
    };
  }, [forget, rowAttribute]);
  useLayoutEffect(() => {
    const left = held.current;
    if (left === null || left.isConnected) return;
    const box = panel.current;
    const id = heldRow.current;
    const rowSelector =
      id === null || rowAttribute === undefined ? null : `[${rowAttribute}="${CSS.escape(id)}"]`;
    const row = rowSelector === null ? null : box?.querySelector(rowSelector);
    const back = from.current;
    forget();
    if (!focusLost()) return;
    if (!causedByReader(left) || outOfSight(left)) return;
    const clips = new Map<Element, boolean>();
    const controls = [
      ...(row?.querySelectorAll<HTMLElement>("button") ?? []),
      ...(box?.querySelectorAll<HTMLElement>("button") ?? []),
    ].filter((control) => inSightNow(control, clips));
    if (focusFirst(controls)) {
      from.current = back;
      return;
    }
    focusFirst([
      back !== null && inSightNow(back, clips) ? back : null,
      document.getElementById("main-content"),
    ]);
  });
  return panel;
}
