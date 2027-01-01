import { type RefObject, useLayoutEffect } from "react";

export const KEYBOARD_MIN_HEIGHT = 150;

export function unmagnifiedHeight(viewport: VisualViewport): number {
  return Math.round(viewport.height * viewport.scale);
}

export interface KeyboardWrites {
  readonly write: (typing: boolean, event: Event | undefined) => void;
  readonly clear: () => void;
}

export function useKeyboardFrame(
  ref: RefObject<HTMLElement | null>,
  enabled: boolean,
  start: (element: HTMLElement, viewport: VisualViewport) => KeyboardWrites
): void {
  useLayoutEffect(() => {
    const element = ref.current;
    const viewport = window.visualViewport;
    if (!enabled || element === null || viewport == null) return;
    const writes = start(element, viewport);
    const write = (event?: Event) => {
      const focused = document.activeElement;
      writes.write(focused instanceof HTMLTextAreaElement && element.contains(focused), event);
    };
    const focusIn = (event: FocusEvent) => {
      if (event.target instanceof HTMLTextAreaElement) write(event);
    };
    window.addEventListener("resize", write);
    viewport.addEventListener("resize", write);
    viewport.addEventListener("scroll", write);
    element.addEventListener("focusin", focusIn);
    write();
    return () => {
      window.removeEventListener("resize", write);
      viewport.removeEventListener("resize", write);
      viewport.removeEventListener("scroll", write);
      element.removeEventListener("focusin", focusIn);
      writes.clear();
    };
  }, [ref, enabled, start]);
}

export function useKeyboardFit(ref: RefObject<HTMLElement | null>, enabled: boolean): void {
  useKeyboardFrame(ref, enabled, capAtVisualViewport);
}

function capAtVisualViewport(element: HTMLElement, viewport: VisualViewport): KeyboardWrites {
  const clear = () => element.style.removeProperty("max-height");
  return {
    clear,
    write: (typing) => {
      if (!typing) {
        clear();
        return;
      }
      const bottom = viewport.offsetTop + viewport.height;
      element.style.maxHeight = `${Math.max(0, bottom - element.getBoundingClientRect().top)}px`;
    },
  };
}
