export const TAB_STOP_ROW = '[role="tree"] [role="treeitem"][tabindex="0"]';

export const FAILED_READ_RETRY = "[data-failed-read] button";

export function nodeRowSelectorOf(id: string): string {
  return `[data-node-row][data-node-id="${CSS.escape(id)}"]`;
}
