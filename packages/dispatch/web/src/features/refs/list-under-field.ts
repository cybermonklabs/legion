import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef } from "react";

import { caretLine } from "../conversation/textarea-edit";
import {
  moveTheScroll,
  placeInView,
  placingRoom,
  scrollportHeight,
  scrollportTop,
  whatScrolls,
} from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";

const LIMIT = "--picker-limit";

const ROUNDING_PX = 1;

export function showInList(option: HTMLElement): void {
  const list = option.closest<HTMLElement>('[role="listbox"]');
  if (list === null) return;
  const at = option.getBoundingClientRect();
  const top = list.getBoundingClientRect().top + list.clientTop;
  const bottom = top + list.clientHeight;
  if (at.top < top) list.scrollTop -= top - at.top;
  else if (at.bottom > bottom) list.scrollTop += at.bottom - bottom;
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
  return underTheBox.room >= height / 2 ? underTheBox : under(typedLineTop(field));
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
  const scroller = whatScrolls(field);
  const bottom = scrollportTop(scroller) + scrollportHeight(scroller);
  if (top === undefined || top >= bottom) return false;
  list.style.removeProperty(LIMIT);
  const { height } = list.getBoundingClientRect();
  const { from, room } = roomUnder(list, field, { bottom, top });
  if (room < height) list.style.setProperty(LIMIT, `${Math.max(height / 4, room)}px`);
  moveTheScroll(field, from - top);
  return true;
}

function showUnder(list: HTMLElement, field: HTMLTextAreaElement): boolean {
  list.style.removeProperty(LIMIT);
  const { height, top } = list.getBoundingClientRect();
  const port = placingRoom(list);
  const roomHere = Math.floor(port.bottom - top);
  if (height <= roomHere + ROUNDING_PX) return true;
  const room = Math.max(roomHere, roomUnder(list, field, port).room);
  if (room < height) list.style.setProperty(LIMIT, `${Math.max(0, room)}px`);
  if (room > 0) placeInView(list, { block: "nearest" });
  if (comeOutFromSticky(list, field)) return false;
  const least = height / 4;
  if (room >= least) return true;
  list.style.setProperty(LIMIT, `${least}px`);
  return false;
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
      last.layoutAbove !== layoutAbove ||
      (last.height !== box.offsetHeight && !readerLeft())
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
  return (moved) =>
    field === undefined || (shown.current?.whole === true && (moved || !readerLeft()));
}
