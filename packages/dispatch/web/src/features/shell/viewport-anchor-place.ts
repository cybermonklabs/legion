import { PANEL_ATTRIBUTE } from "../../components/panel-attribute";

export interface AnchorRow {
  id: string;
  via: "center" | "focus" | "kept" | "pointer" | "view";
}

interface Beside {
  by: number;
  element: Element;
}

export interface Leaving {
  by: number;
  id: string;
  lead: Beside | null;
  trail: Beside | null;
}

export interface ListBefore {
  elements: ReadonlySet<Element>;
  list: Element;
}

export interface Place {
  group: string | null;
  id: string;
  leaving: readonly Leaving[];
  top: number;
}

export interface Snapshot extends AnchorRow, Place {
  listBefore: ListBefore | null;
  scrolls: number;
  selfLeaving: boolean;
  standIn: Place | null;
  windowTop: number | null;
}

export interface PressedRow {
  row: Element;
  top: number;
}

export interface FocusSight {
  focused: Element;
  meets: boolean;
  whole: boolean;
}

export function spaceTaken(element: Element): number {
  const box = element.getBoundingClientRect();
  const after = element.nextElementSibling;
  return (after === null ? box.bottom : after.getBoundingClientRect().top) - box.top;
}

export function beside(element: Element | null, selector: string): Beside | null {
  return element === null || element.matches(selector)
    ? null
    : { by: spaceTaken(element), element };
}

export function freedBy(side: Beside | null): number {
  return side !== null && !side.element.isConnected ? side.by : 0;
}

export interface HeldPlace {
  box: HTMLElement | null;
  group: string | null;
  hostRow: HTMLElement | null;
  id: string;
  inner: { element: Element; top: number } | null;
  offset: number;
  top: number;
}

export interface NamedPlace {
  host: boolean;
  inner: Element | null;
  row: HTMLElement;
  via: AnchorRow["via"];
}

const probeSteps = 5;
const probeStepPx = 8;

export const READER_SCROLL_MS = 500;

export const READER_SCROLL_ACTS = ["keydown", "pointercancel", "pointerdown", "pointerup", "wheel"];

export function rowAtCenter(
  root: HTMLElement,
  selector: string,
  scroller: HTMLElement | null
): HTMLElement | null {
  const rect = root.getBoundingClientRect();
  const box = scroller === null ? null : scroller.getBoundingClientRect();
  const visibleLeft = Math.max(rect.left, box?.left ?? 0);
  const visibleRight = Math.min(rect.right, box?.right ?? window.innerWidth);
  const x = (visibleLeft + visibleRight) / 2;
  const visibleTop = Math.max(rect.top, box === null ? 0 : box.top);
  const visibleBottom = Math.min(rect.bottom, box === null ? window.innerHeight : box.bottom);
  const y = (visibleTop + visibleBottom) / 2;
  const hit = (offset: number): HTMLElement | null =>
    document.elementFromPoint(x, y + offset)?.closest<HTMLElement>(selector) ?? null;

  let found = hit(0);
  for (let step = 1; found === null && step <= probeSteps; step += 1) {
    found = hit(step * probeStepPx);
  }
  for (let step = 1; found === null && step <= probeSteps; step += 1) {
    found = hit(-step * probeStepPx);
  }
  return found !== null && root.contains(found) ? found : null;
}

export function rowWithin(
  root: HTMLElement,
  selector: string,
  node: Element | null
): HTMLElement | null {
  const row = node?.closest<HTMLElement>(selector) ?? null;
  return row !== null && root.contains(row) ? row : null;
}

export function focusedControl(): Element | null {
  const active = document.activeElement;
  const panel = active?.closest(`[${PANEL_ATTRIBUTE}]`);
  if (panel == null || panel.id === "") return active;
  return document.querySelector(`[aria-controls~="${CSS.escape(panel.id)}"]`) ?? active;
}

export function keptIn(element: Element, row: HTMLElement, host: boolean): boolean {
  return element !== row && (host || element === document.activeElement) && row.contains(element);
}
