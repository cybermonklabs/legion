export const TAB_STOP_ROW = '[role="tree"] [role="treeitem"][tabindex="0"]';

export const FAILED_READ_RETRY = "[data-failed-read] button";

export const OUTLINE = '[data-issue-body] [role="tree"]';

export function rowSelectorOf(rowKey: string): string {
  return `[data-node-row][data-row-key="${CSS.escape(rowKey)}"]`;
}

export function nodeRowSelectorOf(id: string): string {
  return `[data-node-row][data-node-id="${CSS.escape(id)}"]`;
}

let leftOn: Element | null = null;

export function leaveFocusToOpening(on: Element | null, moved: AbortSignal): void {
  leftOn = on;
  moved.addEventListener(
    "abort",
    () => {
      leftOn = null;
    },
    { once: true }
  );
}

export function focusIsLeftToOpening(): boolean {
  return leftOn !== null && leftOn === document.activeElement;
}

export function focusedRowIn(tree: HTMLElement | null): HTMLElement | null {
  const row = document.activeElement?.closest<HTMLElement>("[data-node-row]") ?? null;
  return row !== null && tree?.contains(row) === true ? row : null;
}

export function focusedTreeItem(tree: HTMLElement): HTMLElement | null {
  const item = document.activeElement?.closest<HTMLElement>('[role="treeitem"]') ?? null;
  return tree.contains(item) ? item : null;
}

export interface FocusedRowNote {
  readonly index: number;
  readonly key: string;
  readonly node: string | undefined;
}

export function focusedRowNote(
  tree: HTMLElement | null,
  order: readonly string[]
): FocusedRowNote | undefined {
  const row = focusedRowIn(tree);
  const key = row?.dataset.rowKey;
  return key === undefined
    ? undefined
    : { index: order.indexOf(key), key, node: row?.dataset.nodeId };
}

export function nearestRowIn(
  tree: HTMLElement | null,
  order: readonly string[],
  index: number
): HTMLElement | null {
  const key = order[Math.min(index, order.length - 1)];
  return key === undefined ? null : (tree?.querySelector<HTMLElement>(rowSelectorOf(key)) ?? null);
}
