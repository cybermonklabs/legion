import { type FocusEvent, type RefObject, useEffect, useLayoutEffect, useRef } from "react";

import { focusLost, ownStopOf } from "../../components/focus-place";
import { abortOnReaderAct } from "../../components/reader-acts";
import {
  holdWhereItStands,
  putTheBoxAt,
  watchSizesAround,
  whatScrolls,
  whereTheReaderIs,
} from "../../lib/readers-place";
import { ENTRY_CONTROLS } from "../../lib/roving";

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

function untilTheReaderActs(): AbortController {
  const acted = abortOnReaderAct();
  window.addEventListener("touchmove", () => acted.abort(), {
    capture: true,
    passive: true,
    signal: acted.signal,
  });
  return acted;
}

class FocusPlace {
  readonly control: number;
  readonly row: string | undefined;
  page: PagePlace;
  private readonly drawn: HTMLElement;
  private hold: AbortController | undefined;
  private readonly watch = new AbortController();

  constructor(drawn: HTMLElement, control: number, row?: string) {
    this.control = control;
    this.drawn = drawn;
    this.page = pagePlaceAt(drawn);
    this.row = row;
    const { signal } = this.watch;
    document.addEventListener("scroll", this.note, { capture: true, passive: true, signal });
    signal.addEventListener("abort", watchSizesAround(drawn, this.page.box, this.note));
  }

  private readonly note = (): void => {
    if (!this.drawn.isConnected) return;
    const page = pagePlaceAt(this.drawn);
    const held = this.hold?.signal.aborted === false;
    this.page = held ? { ...page, top: this.page.top } : page;
  };

  standAt({ box, top }: PagePlace): void {
    const focused = document.activeElement;
    const scroller = box ?? whatScrolls(this.drawn);
    if (scroller === null && !theWindowMoves(this.drawn)) return;
    this.hold = untilTheReaderActs();
    this.hold.signal.addEventListener("abort", this.note);
    holdWhereItStands(this.drawn, this.hold, {
      box: scroller,
      stays: () => document.activeElement === focused,
      top,
    });
    this.page = { ...pagePlaceAt(this.drawn), top };
  }

  leave(): void {
    this.watch.abort();
    this.hold?.abort();
  }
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
  readonly gapAnswers?: readonly (number | undefined)[];
  readonly places?: (row: HTMLElement) => readonly HTMLElement[];
  readonly standIn?: (row: string) => HTMLElement | null;
}

const NO_ANSWERS: readonly (number | undefined)[] = [];

function entryControls(row: HTMLElement): readonly HTMLElement[] {
  return [...row.querySelectorAll<HTMLElement>(ENTRY_CONTROLS)];
}

export function useReadAgainFocus({
  readingAgain,
  holder,
  rows = holder,
  attribute,
  land,
  gapAnswers = NO_ANSWERS,
  places = entryControls,
  standIn,
}: ReadAgainPlaces): ReadAgainFocus {
  const focused = useRef<FocusPlace | undefined>(undefined);
  const held = useRef<HeldPlace | undefined>(undefined);
  const seenAnswers = useRef(gapAnswers);
  const focusOn = (place: FocusPlace | undefined) => {
    focused.current?.leave();
    focused.current = place;
  };
  const rowOf = (id: string): HTMLElement | null =>
    attribute === undefined
      ? null
      : (rows.current?.querySelector<HTMLElement>(`[${attribute}="${CSS.escape(id)}"]`) ?? null);
  useEffect(
    () => () => {
      held.current?.acted.abort();
      focused.current?.leave();
    },
    []
  );
  useLayoutEffect(() => {
    const answeredAfterGap = gapAnswers.some(
      (answer, at) => answer !== undefined && answer !== seenAnswers.current[at]
    );
    seenAnswers.current = gapAnswers;
    if (readingAgain) {
      const place = focused.current;
      const element = holder.current;
      if (place === undefined || element === null || !focusLost()) return;
      focusOn(undefined);
      element.focus({ preventScroll: true });
      held.current?.acted.abort();
      const acted = untilTheReaderActs();
      element.addEventListener("blur", () => acted.abort(), { signal: acted.signal });
      held.current = { acted, place };
      return;
    }
    if (focusLost()) {
      const lost = focused.current?.row;
      focusOn(undefined);
      if (answeredAfterGap && lost !== undefined) {
        const row = rowOf(lost);
        const instead = standIn === undefined ? null : (row ?? standIn(lost));
        const target = instead ?? (row === null ? holder.current : null);
        if (instead !== null && land !== undefined) land(instead);
        else target?.focus({ preventScroll: true });
      }
    }
    const kept = held.current;
    held.current = undefined;
    if (kept === undefined || kept.acted.signal.aborted) return;
    kept.acted.abort();
    const element = holder.current;
    if (element === null || document.activeElement !== element) return;
    const { control, page, row: id } = kept.place;
    const row = id === undefined ? null : rowOf(id);
    const found = row === null ? [] : places(row);
    const place = found[control] ?? found[0];
    const target =
      row === null
        ? id === undefined
          ? null
          : (standIn?.(id) ?? null)
        : place === undefined || place === row
          ? ownStopOf(row)
          : place;
    if (target === null) {
      if (land === undefined && (page.box !== null || theWindowMoves(element))) {
        putTheBoxAt(page.box, page.scrolled);
      }
      return;
    }
    if (land !== undefined) {
      land(target);
      return;
    }
    target.focus({ preventScroll: true });
    focused.current?.standAt(page);
  });
  return {
    onBlur: ({ currentTarget, relatedTarget, target }) => {
      if (relatedTarget === null) {
        queueMicrotask(() => {
          if (target.isConnected && focusLost()) focusOn(undefined);
        });
      } else if (!currentTarget.contains(relatedTarget)) {
        focusOn(undefined);
      }
    },
    onFocus: ({ target }) => {
      const row = attribute === undefined ? null : target.closest<HTMLElement>(`[${attribute}]`);
      const id = attribute === undefined ? null : row?.getAttribute(attribute);
      focusOn(
        row == null || id == null
          ? new FocusPlace(target, -1)
          : new FocusPlace(row, places(row).indexOf(target), id)
      );
    },
  };
}
