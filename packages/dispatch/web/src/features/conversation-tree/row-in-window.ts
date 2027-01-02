import { ROW_ATTRIBUTE } from "./row-name";

export function rowInWindow(list: HTMLElement, chosen: string | null): string | undefined {
  const rows = [...list.querySelectorAll(`[${ROW_ATTRIBUTE}]`)];
  const startsInWindow = (row: Element) => {
    const { top } = row.getBoundingClientRect();
    return top >= 0 && top < window.innerHeight;
  };
  const held = rows.find((row) => row.getAttribute(ROW_ATTRIBUTE) === chosen);
  const row =
    held !== undefined && startsInWindow(held)
      ? held
      : (rows.find(startsInWindow) ?? rows.find((each) => each.getBoundingClientRect().bottom > 0));
  return row?.getAttribute(ROW_ATTRIBUTE) ?? undefined;
}
