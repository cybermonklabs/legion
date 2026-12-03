import { type RefObject, useLayoutEffect, useRef, useState } from "react";
import { DETAILS_ATTRIBUTE, useMarginDrawer } from "./margin-slot";

/** The mark each control of the view row carries from 1280 px, its name its value, by which the
 *  fit measures it (`useRowFit`): each toggle, the version control, Filter and Keys. */
export const ROW_CONTROL_ATTRIBUTE = "data-row-control";

/** The mark of More's box, at the row's very end, which the fit measures and hands the focus to. */
export const ROW_MORE_ATTRIBUTE = "data-row-more";

/** How a control in More is drawn, and More where nothing is in it: mounted, so a version picked
 *  and words typed stay and its whole width is measured, but taking no room on the row, no press,
 *  no focus and no place in the accessibility tree (`visibility: hidden`), and at the row's start
 *  inside it, so it adds nothing to the page's scroll width. The row is `relative`. */
export const IN_MORE = "invisible absolute top-0 left-0 w-max";

/** More's own button, the first in its box: its menu's items come after it. */
const MORE_BUTTON = `[${ROW_MORE_ATTRIBUTE}] button`;

/**
 * Puts the focus on `control`, a control of the view row, or on More where that control is in
 * More: drawn `IN_MORE`, it takes no focus, and a key that handed the focus to it would leave the
 * focus on the page's body. Escape in the empty words box hands it so as the box shuts into its
 * Filter control (`escape-order.ts`).
 */
export function focusOnRow(control: HTMLElement | null): void {
  const holder = control?.closest(`[${ROW_CONTROL_ATTRIBUTE}]`);
  const inMore =
    holder !== null &&
    holder !== undefined &&
    IN_MORE.split(" ").every((name) => holder.classList.contains(name));
  (inMore ? document.querySelector<HTMLElement>(MORE_BUTTON) : control)?.focus();
}

/** One control of the row, as the fit reads it. */
export interface RowControl {
  /** The room between it and the control before it on the row; the row's first has none. */
  readonly gap: number;
  /** Whether it stays on the row whatever the room: the open words box, and the version control
   *  while its panel is open. */
  readonly pinned?: boolean;
  /** Its whole width, with its count and its words. */
  readonly width: number;
}

/** What the row draws. */
export interface RowFit {
  /** The places, in the row's order, of the controls in More: none where every control fits, and
   *  then no More is drawn. */
  readonly moved: readonly number[];
  /** Whether the row is root R2's one control: not even its first control fits beside More. */
  readonly one: boolean;
}

/**
 * Root R2's rule for the view row from 1280 px (part N's R4): which of its controls the row draws
 * in `room` px, and which go into More. Where every control fits, each is drawn and there is no
 * More. Where they do not, More takes its room at the row's end, a pinned control - the open words
 * box, or the version control while its panel is open - keeps its place, and the controls are
 * kept from the row's start, in its order, for as long as each fits whole; the rest, from the
 * first that does not fit to the row's end, go into More. A control is drawn at its whole width or
 * not at all, so the row never wraps and never runs past its end. Where not even the row's first
 * control fits beside More and the pinned controls, the row is the one control.
 */
export function rowFit({
  controls,
  more,
  room,
}: {
  readonly controls: readonly RowControl[];
  readonly more: Omit<RowControl, "pinned">;
  readonly room: number;
}): RowFit {
  const advance = (control: RowControl, index: number) =>
    control.width + (index === 0 ? 0 : control.gap);
  const whole = controls.reduce((sum, control, index) => sum + advance(control, index), 0);
  if (whole <= room) return { moved: [], one: false };
  let used = controls.reduce(
    (sum, control, index) => (control.pinned === true ? sum + advance(control, index) : sum),
    more.gap + more.width
  );
  const moved: number[] = [];
  for (const [index, control] of controls.entries()) {
    if (control.pinned === true) continue;
    if (moved.length === 0 && used + advance(control, index) <= room) {
      used += advance(control, index);
    } else {
      moved.push(index);
    }
  }
  return used > room || moved[0] === 0 ? { moved: [], one: true } : { moved, one: false };
}

/** One control of the row as last measured: its name (`ROW_CONTROL_ATTRIBUTE`), its whole width
 *  and the gap before it. */
interface MeasuredControl {
  readonly gap: number;
  readonly name: string;
  readonly width: number;
}

/** The row as last measured: its room, its controls in its order, More, and how much of the
 *  row's end Details is drawn over. */
interface RowReading {
  readonly controls: readonly MeasuredControl[];
  /** The width at the row's end that Details' drawer stands over, which no control takes. */
  readonly covered: number;
  readonly more: Omit<RowControl, "pinned">;
  readonly room: number;
}

/** The row before its first reading, which draws every control: nothing is known to overflow. */
const UNREAD: RowReading = { controls: [], covered: 0, more: { gap: 0, width: 0 }, room: 0 };

/** Details' drawer (`margin/Margin.tsx`): fixed at the window's right edge for the window's whole
 *  height and drawn over the page rather than beside it, so the row is as wide with it open as
 *  shut, and while it is open it stands over the row's end. Shut, it is `hidden`, 0 by 0. */
const DETAILS_DRAWER = `aside[${DETAILS_ATTRIBUTE}]`;

/**
 * Measures the row: its room - its width, less the end Details' drawer stands over while it is
 * open, so no control stands under the drawer and a press lands on the control under it - and,
 * where it draws its controls, each control's whole width and the gap before it - the toolbar's
 * between two toggles, the row's before every other control and before More - and More's. The one
 * control draws none of them, so the widths they last measured stand, and the room alone is
 * read; Dashboard, the row's first, draws no count, so whether it fits beside More and the
 * pinned controls does not wait on a count. A reading equal to the one the row last took
 * (`given`) asks for no draw, so a measure that finds the row as it was queues no update.
 */
function measure(
  row: HTMLElement,
  given: { current: RowReading },
  setReading: (next: RowReading) => void
): void {
  const box = row.getBoundingClientRect();
  const rowGap = Number.parseFloat(getComputedStyle(row).columnGap) || 0;
  const drawer = document.querySelector(DETAILS_DRAWER)?.getBoundingClientRect();
  // The row's gap stands between its last control and the drawer, as between two controls: the
  // drawer's resize handle reaches 4 px over the page to its left (`DetailsResizeHandle`), and a
  // control flush with the drawer's edge would stand under it.
  const covered =
    drawer === undefined || drawer.width === 0
      ? 0
      : Math.min(box.width, Math.max(0, box.right - drawer.left + rowGap));
  const room = box.width - covered;
  const toolbar = row.querySelector('[role="toolbar"]');
  let drawn: Omit<RowReading, "covered" | "room"> | undefined;
  if (toolbar !== null) {
    const toolbarGap = Number.parseFloat(getComputedStyle(toolbar).columnGap) || 0;
    drawn = {
      controls: [...row.querySelectorAll(`[${ROW_CONTROL_ATTRIBUTE}]`)].map((control, index) => ({
        gap: index === 0 ? 0 : toolbar.contains(control) ? toolbarGap : rowGap,
        name: control.getAttribute(ROW_CONTROL_ATTRIBUTE) ?? "",
        width: control.getBoundingClientRect().width,
      })),
      more: {
        gap: rowGap,
        width: row.querySelector(`[${ROW_MORE_ATTRIBUTE}]`)?.getBoundingClientRect().width ?? 0,
      },
    };
  }
  const before = given.current;
  const next = { ...before, ...drawn, covered, room };
  const same =
    next.room === before.room &&
    next.covered === before.covered &&
    next.more.gap === before.more.gap &&
    next.more.width === before.more.width &&
    next.controls.length === before.controls.length &&
    next.controls.every(
      (control, index) =>
        control.name === before.controls[index]?.name &&
        control.width === before.controls[index]?.width &&
        control.gap === before.controls[index]?.gap
    );
  if (same) return;
  given.current = next;
  setReading(next);
}

/**
 * The view row's fit (`rowFit`) from the controls' measured boxes, inside `row`, the row's own
 * element: each control carries `ROW_CONTROL_ATTRIBUTE` and More's box `ROW_MORE_ATTRIBUTE`, and a
 * control in More is drawn `IN_MORE`, still at its whole width, so no width depends on the fit and
 * the fit cannot swing back and forth. `pinned` names the controls that stay on the row. Answers
 * the names of the controls in More, in the row's order, and whether the row is the one control.
 * The row is measured by one `ResizeObserver` over the row, every control, More and the drawer: as
 * it first observes each, and again whenever the row or any control changes size - a count
 * arriving, the page's typeface loading, the window moving its edge - or Details' drawer opens,
 * shuts or is drawn wider. A draw of the row reads no box, since each read lays the whole page out
 * again, except a draw that observes a new target or lets one go, or that Details' drawer opens or
 * shuts. A new target - the row's first draw, the version control as the issue read answers - and
 * the drawer's open or shut are read in that draw, before the frame is painted, since the
 * observer's callback for them comes after the paint; a target that went is called back for by
 * nothing. The drawer's `aside` stands on the page shut or open (`margin/Margin.tsx` draws it
 * `hidden` while shut), so its open adds no target, and the row reads the drawer's state
 * (`useMarginDrawer`) to know it; a drawer the shell mounted after the row's last draw is observed
 * and measured in the draw its open brings. Answers, as well, `covered`, the width at the row's end
 * the drawer stands over, which the row keeps clear, so More stands left of it. Where nothing is
 * laid out (happy-dom, whose `ResizeObserver` never calls back, if it has one), every width reads
 * 0, so every control fits. A control that moves into More while it holds the focus hands it to
 * More, since a control in More takes none: the version control, as its panel shuts with the focus
 * in it.
 */
export function useRowFit(
  row: RefObject<HTMLElement | null>,
  pinned: readonly string[]
): { readonly covered: number; readonly moved: readonly string[]; readonly one: boolean } {
  // Whether Details' drawer is open: the row draws again, and reads its box, as it opens or shuts.
  const drawerOpen = useMarginDrawer()?.open;
  // The drawer's state the row's last draw read its box at.
  const readOpen = useRef<boolean | undefined>(undefined);
  const [reading, setReading] = useState(UNREAD);
  // The reading the row's state was last given, which a measure compares its own against.
  const given = useRef(UNREAD);
  const fit = rowFit({
    controls: reading.controls.map((control) => ({
      ...control,
      pinned: pinned.includes(control.name),
    })),
    more: reading.more,
    room: reading.room,
  });
  const moved = fit.moved.map((index) => reading.controls[index]?.name ?? "");
  const sizes = useRef<ResizeObserver | null>(null);
  const watched = useRef(new Set<Element>());
  useLayoutEffect(() => {
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => {
      if (row.current !== null) measure(row.current, given, setReading);
    });
    sizes.current = observer;
    const observed = watched.current;
    return () => {
      observer.disconnect();
      sizes.current = null;
      observed.clear();
    };
  }, [row]);
  useLayoutEffect(() => {
    const element = row.current;
    if (element === null) return;
    const focused = document.activeElement;
    if (
      moved.some(
        (name) =>
          element.querySelector(`[${ROW_CONTROL_ATTRIBUTE}="${name}"]`)?.contains(focused) === true
      )
    ) {
      element.querySelector<HTMLElement>(MORE_BUTTON)?.focus({ preventScroll: true });
    }
    const observer = sizes.current;
    if (observer === null) return;
    const now = new Set([
      element,
      ...element.querySelectorAll(`[${ROW_CONTROL_ATTRIBUTE}], [${ROW_MORE_ATTRIBUTE}]`),
    ]);
    const drawer = document.querySelector(DETAILS_DRAWER);
    if (drawer !== null) now.add(drawer);
    let gone = false;
    for (const target of watched.current) {
      if (now.has(target)) continue;
      observer.unobserve(target);
      watched.current.delete(target);
      gone = true;
    }
    let added = false;
    for (const target of now) {
      if (watched.current.has(target)) continue;
      observer.observe(target);
      watched.current.add(target);
      added = true;
    }
    const turned = readOpen.current !== drawerOpen;
    readOpen.current = drawerOpen;
    if (gone || added || turned) measure(element, given, setReading);
  });
  return { covered: reading.covered, moved, one: fit.one };
}
