import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef } from "react";

import { caretLine } from "../conversation/textarea-edit";
import {
  changeTheBoxRange,
  moveTheScrollToShow,
  placeInView,
  placingRoom,
  scrollportHeight,
  scrollportTop,
  whatScrolls,
} from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";

const LIMIT = "--picker-limit";

const ROUNDING_PX = 1;

const LEAST_PART = 1 / 4;
const PART_UNDER_WHOLE_BOX = 1 / 2;

export function showInList(option: HTMLElement): void {
  const list = option.closest<HTMLElement>('[role="listbox"]');
  if (list === null) return;
  const at = option.getBoundingClientRect();
  const top = list.getBoundingClientRect().top + list.clientTop;
  const bottom = top + list.clientHeight;
  changeTheBoxRange(list, () => {
    if (at.top < top) list.scrollTop -= top - at.top;
    else if (at.bottom > bottom) list.scrollTop += at.bottom - bottom;
  });
}

function isWhole(list: HTMLElement): boolean {
  const { bottom, top } = list.getBoundingClientRect();
  const port = placingRoom(list);
  return top >= port.top - ROUNDING_PX && bottom <= port.bottom + ROUNDING_PX;
}

function typedLineTop(field: HTMLTextAreaElement): number {
  const box = field.getBoundingClientRect();
  const line = caretLine(field);
  if (line === undefined) return box.top;
  const last = box.bottom - field.clientTop - (line.bottom - line.top);
  return Math.max(box.top, Math.min(last, box.top + field.clientTop + line.top - field.scrollTop));
}

function limitTo(list: HTMLElement, room: number, height: number): void {
  if (room < height) list.style.setProperty(LIMIT, `${room}px`);
  else list.style.removeProperty(LIMIT);
}

function footOfTheWindow(field: HTMLElement): number {
  const scroller = whatScrolls(field);
  return Math.min(window.innerHeight, scrollportTop(scroller) + scrollportHeight(scroller));
}

function roomUnder(
  list: HTMLElement,
  field: HTMLTextAreaElement,
  port: Pick<DOMRect, "bottom" | "top">
): { readonly from: number; readonly room: number } {
  const { height, top } = list.getBoundingClientRect();
  const under = (from: number) => ({
    from,
    room: Math.floor(port.bottom - port.top - (top - from)) - ROUNDING_PX,
  });
  const underTheBox = under(field.getBoundingClientRect().top);
  return underTheBox.room >= height * PART_UNDER_WHOLE_BOX
    ? underTheBox
    : under(typedLineTop(field));
}

function footOfStickyOver(field: HTMLTextAreaElement): number | undefined {
  const { left, right } = field.getBoundingClientRect();
  const line = typedLineTop(field) + ROUNDING_PX;
  let over = document.elementFromPoint((left + right) / 2, line);
  for (; over !== null && !over.contains(field); over = over.parentElement) {
    if (window.getComputedStyle(over).position === "sticky") {
      return over.getBoundingClientRect().bottom;
    }
  }
  return undefined;
}

function comeOutFromSticky(list: HTMLElement, field: HTMLTextAreaElement): boolean {
  const top = footOfStickyOver(field);
  const bottom = footOfTheWindow(field);
  if (top === undefined || top >= bottom) return false;
  list.style.removeProperty(LIMIT);
  const { height } = list.getBoundingClientRect();
  const { from, room } = roomUnder(list, field, { bottom, top });
  limitTo(list, Math.max(height * LEAST_PART, room), height);
  moveTheScrollToShow(field, from - top);
  return true;
}

function showUnder(list: HTMLElement, field: HTMLTextAreaElement): boolean {
  list.style.removeProperty(LIMIT);
  const { height, top } = list.getBoundingClientRect();
  const port = placingRoom(list);
  const roomHere = Math.floor(port.bottom - top);
  if (height <= roomHere + ROUNDING_PX) return true;
  const room = Math.max(roomHere, roomUnder(list, field, port).room);
  limitTo(list, Math.max(0, room), height);
  if (room > 0) placeInView(list, { block: "nearest" });
  if (comeOutFromSticky(list, field)) return false;
  const least = height * LEAST_PART;
  const drawn = list.getBoundingClientRect();
  if (drawn.height >= least && drawn.bottom <= placingRoom(list).bottom + ROUNDING_PX) return true;
  const stands = Math.floor(footOfTheWindow(field) - drawn.top);
  const keepsHeight = drawn.top < top || stands <= 0;
  limitTo(list, keepsHeight ? Math.max(least, stands) : stands, height);
  return stands >= least;
}

interface Shown {
  readonly height: number;
  readonly layoutAbove: string | undefined;
  readonly top: number;
  readonly whole: boolean;
}

export function useListUnderField({
  field,
  layoutAbove,
  list,
  open,
  option,
}: {
  readonly field: RefObject<HTMLTextAreaElement | null> | undefined;
  readonly layoutAbove: string | undefined;
  readonly list: RefObject<HTMLElement | null>;
  readonly open: boolean;
  readonly option: RefObject<HTMLElement | null>;
}): (moved: boolean) => boolean {
  const shown = useRef<Shown | undefined>(undefined);
  const scrolledAway = useRef(false);
  const readerLeft = useCallback(() => scrolledAway.current || theReaderIsScrolling(), []);
  const show = () => {
    const box = list.current;
    const text = field?.current ?? null;
    if (box === null || text === null) return;
    const whole = showUnder(box, text);
    if (option.current !== null) showInList(option.current);
    const { top } = box.getBoundingClientRect();
    shown.current = { height: box.offsetHeight, layoutAbove, top, whole };
  };
  const showNow = useRef(show);
  showNow.current = show;
  useLayoutEffect(() => {
    const box = list.current;
    if (!open || box === null) {
      shown.current = undefined;
      return;
    }
    const last = shown.current;
    if (
      last === undefined ||
      ((last.layoutAbove !== layoutAbove || last.height !== box.offsetHeight) && !readerLeft())
    )
      show();
  });
  useEffect(() => {
    const text = field?.current ?? null;
    if (!open || text === null) return;
    const typed = () => {
      scrolledAway.current = false;
    };
    const resized = () => {
      if (!readerLeft()) showNow.current();
    };
    const release = watchTheReadersScroll(() => {
      const box = list.current;
      const last = shown.current;
      if (box === null || last === undefined) return;
      const moved = Math.abs(box.getBoundingClientRect().top - last.top) > ROUNDING_PX;
      scrolledAway.current = moved && !isWhole(box);
    });
    text.addEventListener("input", typed);
    window.addEventListener("resize", resized);
    return () => {
      release();
      text.removeEventListener("input", typed);
      window.removeEventListener("resize", resized);
      scrolledAway.current = false;
    };
  }, [field, list, open, readerLeft]);
  return useCallback(
    (moved) => {
      const last = shown.current;
      return last !== undefined && (readerLeft() ? moved : last.whole);
    },
    [readerLeft]
  );
}
