import { MENU_POPUP, MENU_ROW } from "../ui/list-row";

export function createMenuList(doc: Document, options: { readonly name: string }): HTMLDivElement {
  const list = doc.createElement("div");
  list.className = MENU_POPUP;
  list.setAttribute("role", "menu");
  list.setAttribute("aria-label", options.name);
  return list;
}

export function createMenuItem(
  doc: Document,
  options: { readonly label: string }
): HTMLButtonElement {
  const item = doc.createElement("button");
  item.type = "button";
  item.tabIndex = -1;
  item.className = MENU_ROW;
  item.setAttribute("data-design-focus", "");
  item.setAttribute("role", "menuitem");
  item.textContent = options.label;
  return item;
}

export function highlightMenuItem(item: Element, highlighted: boolean): void {
  item.toggleAttribute("data-highlighted", highlighted);
}
