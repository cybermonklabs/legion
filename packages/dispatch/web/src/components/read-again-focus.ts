import { type FocusEvent, type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import {
  moveTheBox,
  putTheBoxAt,
  whatScrolls,
  whereTheReaderIs,
} from "../features/doc/readers-place";
import { ENTRY_CONTROLS } from "../features/shell/roving";
import { focusLost, ownStopOf } from "./focus-place";
import { abortOnReaderAct } from "./reader-acts";

interface PagePlace {
  readonly box: HTMLElement | null;
  readonly scrolled: number;
  readonly top: number;
}

function pagePlaceAt(drawn: HTMLElement): PagePlace {
  const box = whatScrolls(drawn);
  return { box, scrolled: whereTheReaderIs(box), top: drawn.getBoundingClientRect().top };
}

function theWindowMoves(row: HTMLElement): boolean {
  for (let box = row.parentElement; box !== null; box = box.parentElement) {
    const { position } = window.getComputedStyle(box);
    if (position === "fixed" || position === "sticky") return false;
  }
  return true;
}

function holdWhereItStood(row: HTMLElement, target: HTMLElement, page: PagePlace): void {
  const box = page.box ?? whatScrolls(row);
  if (box === null && !theWindowMoves(row)) return;
  const put = () => moveTheBox(box, row.getBoundingClientRect().top - page.top);
  put();
  if (typeof ResizeObserver === "undefined") return;
  const acted = abortOnReaderAct();
  const sizes = new ResizeObserver(() => {
    if (document.activeElement === target) put();
    else acted.abort();
  });
  for (let part = row.parentElement; part !== null && part !== box; part = part.parentElement) {
    sizes.observe(part);
  }
  acted.signal.addEventListener("abort", () => sizes.disconnect());
}

interface FocusPlace {
  readonly control: number;
  readonly drawn: HTMLElement;
  page: PagePlace;
  readonly row: string | undefined;
}

interface HeldPlace {
  readonly acted: AbortController;
  readonly place: FocusPlace;
}

export interface ReadAgainFocus {
  readonly onBlur: (event: FocusEvent<HTMLElement>) => void;
  readonly onFocus: (event: FocusEvent<HTMLElement>) => void;
}

export interface ReadAgainPlaces {
  readonly readingAgain: boolean;
  readonly holder: RefObject<HTMLElement | null>;
  readonly rows?: RefObject<HTMLElement | null>;
  readonly attribute?: string;
  readonly land?: (element: HTMLElement) => void;
}

function untilTheReaderActs(holder: HTMLElement): AbortController {
  const acted = abortOnReaderAct();
  holder.addEventListener("blur", () => acted.abort(), { signal: acted.signal });
  return acted;
}

export function useReadAgainFocus({
  readingAgain,
  holder,
  rows = holder,
  attribute,
  land,
}: ReadAgainPlaces): ReadAgainFocus {
  const focused = useRef<FocusPlace | undefined>(undefined);
  const held = useRef<HeldPlace | undefined>(undefined);
  useEffect(() => () => held.current?.acted.abort(), []);
  useEffect(() => {
    const note = () => {
      const place = focused.current;
      if (place?.drawn.isConnected) place.page = pagePlaceAt(place.drawn);
    };
    document.addEventListener("scroll", note, { capture: true, passive: true });
    return () => document.removeEventListener("scroll", note, { capture: true });
  }, []);
  useLayoutEffect(() => {
    if (readingAgain) {
      const place = focused.current;
      const element = holder.current;
      if (place === undefined || element === null || !focusLost()) return;
      focused.current = undefined;
      element.focus({ preventScroll: true });
      held.current?.acted.abort();
      held.current = { acted: untilTheReaderActs(element), place };
      return;
    }
    if (focusLost()) focused.current = undefined;
    const kept = held.current;
    held.current = undefined;
    if (kept === undefined || kept.acted.signal.aborted) return;
    kept.acted.abort();
    if (document.activeElement !== holder.current) return;
    const { control, page, row: id } = kept.place;
    const row =
      id === undefined || attribute === undefined
        ? null
        : rows.current?.querySelector<HTMLElement>(`[${attribute}="${CSS.escape(id)}"]`);
    if (row == null) {
      if (land === undefined) putTheBoxAt(page.box, page.scrolled);
      return;
    }
    const controls = row.querySelectorAll<HTMLElement>(ENTRY_CONTROLS);
    const target = controls.item(control) ?? controls.item(0) ?? ownStopOf(row);
    if (land !== undefined) {
      land(target);
      return;
    }
    target.focus({ preventScroll: true });
    holdWhereItStood(row, target, page);
  });
  return {
    onBlur: ({ currentTarget, relatedTarget, target }) => {
      if (relatedTarget === null) {
        queueMicrotask(() => {
          if (target.isConnected && focusLost()) focused.current = undefined;
        });
      } else if (!currentTarget.contains(relatedTarget)) {
        focused.current = undefined;
      }
    },
    onFocus: ({ target }) => {
      const row = attribute === undefined ? null : target.closest<HTMLElement>(`[${attribute}]`);
      const id = attribute === undefined ? null : row?.getAttribute(attribute);
      focused.current =
        row == null || id == null
          ? { control: -1, drawn: target, page: pagePlaceAt(target), row: undefined }
          : {
              control: [...row.querySelectorAll(ENTRY_CONTROLS)].indexOf(target),
              drawn: row,
              page: pagePlaceAt(row),
              row: id,
            };
    },
  };
}
