import { treeRow } from "./issue-page-m";
import { expect, type Page } from "./test";

export async function focusTreeRow(page: Page, row: string): Promise<void> {
  const drawn = treeRow(page, row);
  await drawn.focus();
  await expect(drawn, `${row} did not take the focus`).toBeFocused();
}

export function focusedTreeRow(page: Page): Promise<string | null> {
  return page.evaluate(
    () => document.activeElement?.closest("[data-tree-row]")?.getAttribute("data-tree-row") ?? null
  );
}
