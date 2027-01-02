import { whatScrollsAt } from "../../lib/readers-place";
import { ROW_ATTRIBUTE } from "./row-name";

export function rowInWindow(list: HTMLElement, chosen: string | null): string | undefined {
  const rows = [...list.querySelectorAll(`[${ROW_ATTRIBUTE}]`)];
  const box = whatScrollsAt(list)?.getBoundingClientRect();
  const from = Math.max(0, box?.top ?? 0);
  const to = Math.min(window.innerHeight, box?.bottom ?? window.innerHeight);
  const startsInWindow = (row: Element) => {
    const { top } = row.getBoundingClientRect();
    return top >= from && top < to;
  };
  const reachesIntoWindow = (row: Element) => {
    const { bottom, top } = row.getBoundingClientRect();
    return bottom > from && top < to;
  };
  const held = rows.find((row) => row.getAttribute(ROW_ATTRIBUTE) === chosen);
  const row =
    held !== undefined && startsInWindow(held)
      ? held
      : (rows.find(startsInWindow) ?? rows.find(reachesIntoWindow));
  return row?.getAttribute(ROW_ATTRIBUTE) ?? undefined;
}
