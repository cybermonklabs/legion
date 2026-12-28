import type { ControlSize } from "@legion/design/ui/compact";

export type { ControlSize };
export { controlPadding, controlSidePadding, toolbarHeight } from "@legion/design/ui/compact";

export const CONTROL = Object.freeze({
  barAction: "bar-action",
  chip: "chip",
  columnFilter: "column-filter",
  columnsMenu: "columns-menu",
  controlRow: "control-row",
  dataTable: "data-table",
  displayMenu: "display-menu",
  moreMenu: "more-menu",
  pager: "pager",
  panelTrigger: "panel-trigger",
  peoplePicker: "people-picker",
  searchBox: "search-box",
  segmentedControl: "segmented-control",
  selectionBar: "selection-bar",
  splitButton: "split-button",
  tableShell: "table-shell",
  viewPanel: "view-panel",
} as const);

export type ControlName = (typeof CONTROL)[keyof typeof CONTROL];

export function controlIn(root: ParentNode, name: ControlName): HTMLElement | null {
  return root.querySelector<HTMLElement>(`[data-control="${name}"]`);
}

function spokenName(node: Node): string {
  if (node instanceof Element) {
    if (node.getAttribute("aria-hidden") === "true") return "";
    const label = node.getAttribute("aria-label");
    if (label !== null) return label;
  }
  if (node.nodeType === Node.TEXT_NODE) return node.textContent ?? "";
  return [...node.childNodes].map(spokenName).join("");
}

export function namedControlIn(
  root: ParentNode,
  name: ControlName,
  label: string
): HTMLElement | null {
  const named = root.querySelectorAll<HTMLElement>(`[data-control="${name}"]`);
  return [...named].find((control) => spokenName(control).trim() === label) ?? null;
}

export function barActionOrMoreIn(root: ParentNode | null, label: string): HTMLElement | null {
  if (root === null) return null;
  return namedControlIn(root, CONTROL.barAction, label) ?? controlIn(root, CONTROL.moreMenu);
}

export const NARROW_BELOW = 640;

export const glyphTarget: Record<ControlSize, string> = {
  comfortable: "min-h-11 min-w-11",
  compact: "min-h-11 min-w-11 md:min-h-8 md:min-w-8",
  toolbar: "min-h-11 min-w-11 md:min-h-8 md:min-w-8",
};
