import { type RefObject, useLayoutEffect } from "react";
import { remPixels } from "../lib/rem-pixels";

export const OVER_INSET_PROPERTY = "--selection-bar-over";

export const TOP_ROOM_PROPERTY = "--selection-bar-room";

export const TOP_ROOM_ATTRIBUTE = "data-selection-bar-room";

interface Band {
  readonly over: number;
  readonly page: HTMLElement | null;
  readonly room: number;
}

const NO_BAND: Band = { over: 0, page: null, room: 0 };

const bands = new Map<Element, Band>();

let roomPage: HTMLElement | null = null;

function writePixels(style: CSSStyleDeclaration, property: string, pixels: number): void {
  const value = pixels === 0 ? "" : `${pixels}px`;
  if (style.getPropertyValue(property) === value) return;
  if (value === "") style.removeProperty(property);
  else style.setProperty(property, value);
}

function writeRoom(page: HTMLElement | null, pixels: number): void {
  const next = pixels > 0 ? page : null;
  if (roomPage !== null && roomPage !== next) {
    roomPage.removeAttribute(TOP_ROOM_ATTRIBUTE);
    roomPage.style.removeProperty(TOP_ROOM_PROPERTY);
  }
  roomPage = next;
  if (next === null) return;
  next.setAttribute(TOP_ROOM_ATTRIBUTE, "");
  writePixels(next.style, TOP_ROOM_PROPERTY, pixels);
}

function writeBands(): void {
  const all = [...bands.values()];
  writePixels(
    document.documentElement.style,
    OVER_INSET_PROPERTY,
    Math.ceil(Math.max(0, ...all.map(({ over }) => over)))
  );
  const widest = all.reduce((best, band) => (band.room > best.room ? band : best), NO_BAND);
  writeRoom(widest.page, Math.ceil(widest.room));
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

function roomAbove(page: HTMLElement, over: number): number {
  const top = page.getBoundingClientRect().top + window.scrollY;
  return Math.max(0, over - top - (Number.parseFloat(getComputedStyle(page).paddingTop) || 0));
}

function bandOf(element: HTMLElement): Band {
  const { position, top } = getComputedStyle(element);
  if (position === "sticky" && standsOverTheDocument(element)) {
    const over = (Number.parseFloat(top) || 0) + element.offsetHeight + remPixels();
    return { ...NO_BAND, over };
  }
  if (position !== "fixed") return NO_BAND;
  const over = element.getBoundingClientRect().bottom + remPixels();
  const page = element.closest("main");
  return { over, page, room: page === null ? 0 : roomAbove(page, over) };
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
