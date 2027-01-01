import { type RefObject, useEffect, useLayoutEffect, useRef, useState } from "react";
import { moveTheBox, whereTheReaderIs } from "../doc/readers-place";
import { DETAILS_ATTRIBUTE } from "./margin-slot";

export const IDENTITY_HEIGHT_PROPERTY = "--issue-identity-height";

export const HEADER_SCROLLS_QUERY = "(max-width: 760px)";

export const DETAILS_IN_VIEW_ROW_QUERY = "(max-width: 479px)";

export const FILTER_ROW_ATTRIBUTE = "data-filter-row";

const CONDENSED_AFTER = 40;

export const FOOT_HEIGHT_PROPERTY = "--issue-composer-height";

export const FOOT_BOX_ATTRIBUTE = "data-foot-box";

export const FOOT_BOX = `[${FOOT_BOX_ATTRIBUTE}]`;

export const FOOT_BOX_TEST_ID = "issue-composer";

export const CLEARANCE = 8;

function roomOnScreen(): { clear: number; floor: number } {
  const published = getComputedStyle(document.documentElement);
  const height = (property: string) => {
    const value = Number.parseFloat(published.getPropertyValue(property));
    return Number.isFinite(value) ? value : 0;
  };
  return {
    clear: height(IDENTITY_HEIGHT_PROPERTY),
    floor: window.innerHeight - height(FOOT_HEIGHT_PROPERTY),
  };
}

export function inRoom(element: HTMLElement): boolean {
  const { clear, floor } = roomOnScreen();
  const box = element.getBoundingClientRect();
  return box.bottom > clear && box.top < floor;
}

export function useHeldInRoom(
  item: RefObject<HTMLElement | null>,
  focused: boolean
): RefObject<HTMLElement | null> {
  const seen = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const element = item.current;
    seen.current = null;
    if (!focused || element === null) return;
    const read = () => {
      const held = document.activeElement;
      seen.current =
        held instanceof HTMLElement && held !== element && element.contains(held) && inRoom(held)
          ? held
          : null;
    };
    read();
    const ended = new AbortController();
    window.addEventListener("scroll", read, { capture: true, passive: true, signal: ended.signal });
    element.addEventListener("focusin", read, { signal: ended.signal });
    return () => ended.abort();
  }, [focused, item]);
  return seen;
}

export function partToPlace(item: HTMLElement, seen: HTMLElement | null): HTMLElement {
  const { clear, floor } = roomOnScreen();
  if (item.getBoundingClientRect().height <= floor - clear) return item;
  return seen !== null && seen === document.activeElement ? seen : item;
}

export function bringOnScreen(element: HTMLElement): void {
  if (element.closest(`aside[${DETAILS_ATTRIBUTE}]`) !== null) {
    // that box, and moves no box the page's place-keeping watches.
    element.scrollIntoView({ block: "nearest" });
    return;
  }
  const { clear, floor } = roomOnScreen();
  const box = element.getBoundingClientRect();
  if (box.top >= clear && box.bottom <= floor) return;
  const spare = floor - clear - box.height;
  const room = spare >= 0 ? Math.min(CLEARANCE, spare / 2) : CLEARANCE;
  moveTheBox(
    null,
    box.bottom > floor && spare >= 0 ? box.bottom - floor + room : box.top - clear - room
  );
}

export function useIdentityBlock(
  ref: RefObject<HTMLElement | null>,
  restoringTo?: number
): { condensed: boolean; scrolled: boolean } {
  const [stuck, setStuck] = useState(false);
  const [scrolled, setScrolled] = useState(false);

  useLayoutEffect(() => {
    const block = ref.current;
    if (block === null) return;
    const narrow = window.matchMedia(HEADER_SCROLLS_QUERY);
    const sizes = new ResizeObserver(() => publish());
    let watched: Element | null = null;
    const publish = () => {
      const row = document.querySelector(`[${FILTER_ROW_ATTRIBUTE}]`);
      if (row !== watched) {
        if (watched !== null) sizes.unobserve(watched);
        if (row !== null) sizes.observe(row);
        watched = row;
      }
      const band = narrow.matches ? stickyAncestor(row) : block;
      document.documentElement.style.setProperty(
        IDENTITY_HEIGHT_PROPERTY,
        `${band === null ? 0 : Math.round(band.getBoundingClientRect().height)}px`
      );
    };
    sizes.observe(block);
    narrow.addEventListener("change", publish);
    publish();
    return () => {
      sizes.disconnect();
      narrow.removeEventListener("change", publish);
      document.documentElement.style.removeProperty(IDENTITY_HEIGHT_PROPERTY);
    };
  }, [ref]);

  useEffect(() => {
    if (ref.current === null) return;
    const narrow = window.matchMedia(HEADER_SCROLLS_QUERY);
    const measure = () => {
      const under = narrow.matches ? 0 : whereTheReaderIs(null);
      setScrolled(under > 0);
      setStuck(under > CONDENSED_AFTER);
    };
    window.addEventListener("scroll", measure, { passive: true });
    window.addEventListener("resize", measure);
    narrow.addEventListener("change", measure);
    measure();
    return () => {
      window.removeEventListener("scroll", measure);
      window.removeEventListener("resize", measure);
      narrow.removeEventListener("change", measure);
    };
  }, [ref]);

  if (restoringTo === undefined) return { condensed: stuck, scrolled };
  const under = window.matchMedia(HEADER_SCROLLS_QUERY).matches ? 0 : restoringTo;
  return { condensed: under > CONDENSED_AFTER, scrolled: under > 0 };
}

export function useTitleGone(
  line: RefObject<HTMLElement | null>,
  title: RefObject<HTMLElement | null>
): boolean {
  const [gone, setGone] = useState(false);
  useEffect(() => {
    const narrow = window.matchMedia(HEADER_SCROLLS_QUERY);
    const measure = () => {
      const lineBox = line.current?.getBoundingClientRect();
      const titleBox = title.current?.getBoundingClientRect();
      setGone(
        !narrow.matches &&
          lineBox !== undefined &&
          titleBox !== undefined &&
          lineBox.height > 0 &&
          titleBox.height > 0 &&
          titleBox.bottom <= lineBox.bottom
      );
    };
    const sizes = new ResizeObserver(measure);
    if (title.current !== null) sizes.observe(title.current);
    window.addEventListener("scroll", measure, { passive: true });
    window.addEventListener("resize", measure);
    narrow.addEventListener("change", measure);
    measure();
    return () => {
      sizes.disconnect();
      window.removeEventListener("scroll", measure);
      window.removeEventListener("resize", measure);
      narrow.removeEventListener("change", measure);
    };
  }, [line, title]);
  return gone;
}

function stickyAncestor(element: Element | null): Element | null {
  for (let at = element; at !== null; at = at.parentElement) {
    if (getComputedStyle(at).position === "sticky") return at;
  }
  return null;
}

export const VIEW_ROW_HEIGHT_PROPERTY = "--issue-view-row-height";

/** Publishes the row's height as `--issue-view-row-height` while the row sticks at the top. */
export function useViewRowHeight(ref: RefObject<HTMLElement | null>): void {
  useLayoutEffect(() => {
    const row = ref.current;
    if (row === null) return;
    const narrow = window.matchMedia(HEADER_SCROLLS_QUERY);
    const publish = () => {
      const stays = getComputedStyle(row).position === "sticky";
      document.documentElement.style.setProperty(
        VIEW_ROW_HEIGHT_PROPERTY,
        `${stays ? Math.round(row.getBoundingClientRect().height) : 0}px`
      );
    };
    const sizes = new ResizeObserver(publish);
    sizes.observe(row);
    narrow.addEventListener("change", publish);
    publish();
    return () => {
      sizes.disconnect();
      narrow.removeEventListener("change", publish);
      document.documentElement.style.removeProperty(VIEW_ROW_HEIGHT_PROPERTY);
    };
  }, [ref]);
}
