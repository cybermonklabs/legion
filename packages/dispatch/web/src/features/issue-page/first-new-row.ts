import { ownStopOf } from "../../components/focus-place";
import {
  type FirstNewRow,
  type FirstNewRowOptions,
  type RowPlace,
  useFirstNewRowIn,
} from "../../hooks/useFirstNewRow";
import { ENTRY_CONTROLS } from "../../lib/roving";
import { bringOnScreen, inRoom } from "./identity-block";

export function controlOrRow(row: HTMLElement): HTMLElement {
  return row.querySelector<HTMLElement>(ENTRY_CONTROLS) ?? ownStopOf(row);
}

export function lastRowOf(list: HTMLElement | null): HTMLElement | null {
  const last = list?.lastElementChild;
  return last instanceof HTMLElement ? ownStopOf(last) : null;
}

export const ISSUE_PAGE_PLACE: RowPlace = Object.freeze({ bringOnScreen, inRoom });

export function useFirstNewRow<List extends HTMLElement>(
  options: Omit<FirstNewRowOptions<List>, "place">
): FirstNewRow<List> {
  return useFirstNewRowIn<List>({ ...options, place: ISSUE_PAGE_PLACE });
}
