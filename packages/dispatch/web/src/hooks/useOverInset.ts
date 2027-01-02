import { type RefObject, useLayoutEffect } from "react";
import { remPixels } from "../lib/rem-pixels";

export const OVER_INSET_PROPERTY = "--selection-bar-over";

const bands = new Map<Element, number>();

function writeBands(): void {
  const style = document.documentElement.style;
  const pixels = Math.ceil(Math.max(0, ...bands.values()));
  const value = pixels === 0 ? "" : `${pixels}px`;
  if (style.getPropertyValue(OVER_INSET_PROPERTY) === value) return;
  if (value === "") style.removeProperty(OVER_INSET_PROPERTY);
  else style.setProperty(OVER_INSET_PROPERTY, value);
}

function standsOverTheDocument(element: HTMLElement): boolean {
  for (let box = element.parentElement; box !== null; box = box.parentElement) {
    if (box === document.body || box === document.documentElement) return true;
    const { overflowX, overflowY } = getComputedStyle(box);
    if (![overflowX, overflowY].every((value) => value === "visible" || value === "clip")) {
      return false;
    }
  }
  return true;
}

function bandOf(element: HTMLElement): number {
  const { position, top } = getComputedStyle(element);
  if (position === "fixed") return element.getBoundingClientRect().bottom + remPixels();
  if (position !== "sticky" || !standsOverTheDocument(element)) return 0;
  return (Number.parseFloat(top) || 0) + element.offsetHeight + remPixels();
}

export function useOverInset(ref: RefObject<HTMLElement | null>, active: boolean): void {
  useLayoutEffect(() => {
    const element = ref.current;
    if (!active || element === null) return;
    const measure = () => {
      bands.set(element, bandOf(element));
      writeBands();
    };
    const sizes = new ResizeObserver(measure);
    sizes.observe(element);
    window.addEventListener("resize", measure);
    measure();
    return () => {
      sizes.disconnect();
      window.removeEventListener("resize", measure);
      bands.delete(element);
      writeBands();
    };
  }, [active, ref]);
}
