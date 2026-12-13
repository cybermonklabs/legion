import { moveTheBox, whereTheReaderIs } from "../shell/readers-place";
import { firstFocusableIn } from "./focus-place";

export interface Span {
  readonly bottom: number;
  readonly top: number;
}

export function shownSpan(box: Element): Span {
  const top = box.getBoundingClientRect().top + box.clientTop;
  return { bottom: top + box.clientHeight, top };
}

export function scrollToShow(box: Element, span: Span, shown: Span): void {
  let by = 0;
  if (span.top < shown.top) by = span.top - shown.top;
  else if (span.bottom > shown.bottom) by = span.bottom - shown.bottom;
  if (by !== 0) box.scrollTop += by;
}

export type PanelDismissal = "dialog" | "escape" | "gone" | "press" | "tab";

function stuckSide(child: Element): "bottom" | "top" | null {
  const { bottom, position, top } = getComputedStyle(child);
  if (position !== "sticky") return null;
  if (top !== "auto" && top !== "") return "top";
  return bottom !== "auto" && bottom !== "" ? "bottom" : null;
}

export function uncoveredSpan(panel: Element, control: Element): Span {
  let { bottom, top } = shownSpan(panel);
  for (const child of panel.children) {
    if (child.contains(control)) continue;
    const side = stuckSide(child);
    if (side === null) continue;
    const box = child.getBoundingClientRect();
    if (side === "top") top = Math.max(top, box.bottom);
    else if (side === "bottom") bottom = Math.min(bottom, box.top);
  }
  return { bottom, top };
}

/** A clipped list must leave one real option visible between its sticky search and foot. */
function leastHeight(panel: HTMLElement): number {
  const { paddingBottom, paddingTop } = getComputedStyle(panel);
  let least =
    panel.offsetHeight -
    panel.clientHeight +
    (Number.parseFloat(paddingTop) || 0) +
    (Number.parseFloat(paddingBottom) || 0);
  const stuck: Element[] = [];
  for (const child of panel.children) {
    if (stuckSide(child) === null) continue;
    stuck.push(child);
    least += child.getBoundingClientRect().height;
  }
  const row = firstFocusableIn(panel, (control) => !stuck.some((child) => child.contains(control)));
  return least + (row?.getBoundingClientRect().height ?? 0);
}

/** Only an opening placement may move the anchor; subsequent reader scrolls must win. */
function moveAnchor(anchor: HTMLElement, by: number): void {
  let left = by;
  for (let box: HTMLElement | null = anchor; box !== null && left !== 0; box = box.parentElement) {
    const { overflowY, position } = getComputedStyle(box);
    const page = box === document.documentElement;
    if (box !== anchor && (page || overflowY === "auto" || overflowY === "scroll")) {
      const scroller = page ? null : box;
      const shown = page ? { bottom: window.innerHeight, top: 0 } : uncoveredSpan(box, anchor);
      const at = anchor.getBoundingClientRect();
      const scrolled = whereTheReaderIs(scroller);
      const step =
        left > 0
          ? Math.min(left, box.scrollHeight - box.clientHeight - scrolled, at.top - shown.top)
          : Math.max(left, -scrolled, at.bottom - shown.bottom);
      if (Math.sign(step) === Math.sign(left)) {
        moveTheBox(scroller, step);
        left -= at.top - anchor.getBoundingClientRect().top;
      }
    }
    if (position === "fixed" || position === "sticky") return;
  }
}

export interface PanelPlacement {
  readonly side: "top" | "bottom";
  readonly top: number;
  readonly maxHeight?: number;
}

/** Base UI owns positioning; this supplies its side and usable-height constraint. */
export function placePanel(
  anchor: HTMLElement,
  panel: HTMLElement,
  allowScroll: boolean,
  heightCap = Number.POSITIVE_INFINITY,
  sideOffset = 4
): PanelPlacement {
  const height = Math.min(panel.scrollHeight + panel.offsetHeight - panel.clientHeight, heightCap);
  const placed = (at: DOMRect, floor: number): { short: number; spot: PanelPlacement } => {
    const below = window.innerHeight - 8 - (at.bottom + sideOffset);
    const above = at.top - sideOffset - 8;
    if (height <= below)
      return { short: 0, spot: { side: "bottom", top: Math.max(8, at.bottom + sideOffset) } };
    if (below >= above) {
      const room = Math.max(below, 0);
      const maxHeight = Math.max(room, floor);
      return {
        short: maxHeight - room,
        spot: { side: "bottom", maxHeight, top: Math.max(8, at.bottom + sideOffset) },
      };
    }
    if (height <= above)
      return { short: 0, spot: { side: "top", top: at.top - sideOffset - height } };
    const maxHeight = Math.max(Math.max(above, 0), floor);
    return {
      short: above - maxHeight,
      spot: { side: "top", maxHeight, top: Math.max(8, at.top - sideOffset - maxHeight) },
    };
  };
  const at = anchor.getBoundingClientRect();
  let { spot } = placed(at, Number.NEGATIVE_INFINITY);
  if (allowScroll && spot.maxHeight !== undefined) {
    const least = Math.min(leastHeight(panel), height);
    const floored = placed(at, least);
    if (floored.short !== 0) {
      moveAnchor(anchor, floored.short);
      spot = placed(anchor.getBoundingClientRect(), Number.NEGATIVE_INFINITY).spot;
    } else {
      spot = floored.spot;
    }
  }
  return spot;
}
