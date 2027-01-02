import { CONTROL } from "../components/control-names";
import { PANEL_ATTRIBUTE } from "../components/panel-attribute";
import { ROW_SELECTOR } from "../components/row-marker";

export const DIALOG = `[role="dialog"], [${PANEL_ATTRIBUTE}]`;

export const SELECTION_BAR = `[data-control="${CONTROL.selectionBar}"]`;

export const PRESS_REGION = `${DIALOG}, ${SELECTION_BAR}`;

export const SIDE_LANDMARK = "aside, nav";

export function rowsAround(element: Element): Element[] {
  const rows: Element[] = [];
  for (
    let row = element.closest(ROW_SELECTOR);
    row !== null;
    row = row.parentElement?.closest(ROW_SELECTOR) ?? null
  ) {
    rows.push(row);
  }
  return rows;
}

const MARK = 'input[type="checkbox"]:not([aria-hidden="true"]), [role="checkbox"]';

export function rowMarkAt(element: Element): Element | null {
  const mark = element.closest(MARK);
  return mark !== null && mark.closest(ROW_SELECTOR) !== null ? mark : null;
}

export const barSelections = new WeakMap<Element, () => readonly Element[]>();

export function registerBarSelection(bar: Element, marked: () => readonly Element[]): () => void {
  barSelections.set(bar, marked);
  return () => {
    if (barSelections.get(bar) === marked) barSelections.delete(bar);
  };
}

export function markedListAround(bar: Element, marked: readonly Element[]): Element | null {
  for (let around = bar.parentElement; around !== null; around = around.parentElement) {
    for (const row of marked) {
      if (around.contains(row)) return around;
    }
  }
  return null;
}
