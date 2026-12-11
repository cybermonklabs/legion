import { MENU_ITEM_CLASS, MENU_LIST_CLASS } from "../components/recipes";
import { keepEditorFocus } from "./button";

export interface DomMenuListOptions {
  role?: "menu" | "listbox";
  ariaLabel?: string;
  inModal?: boolean;
  className?: string;
}

export function createMenuList(doc: Document, options: DomMenuListOptions = {}): HTMLDivElement {
  const list = doc.createElement("div");
  const layer = options.inModal ? "z-popup-modal" : "z-popup";
  const own = `${MENU_LIST_CLASS} ${layer}`;
  list.className = options.className ? `${own} ${options.className}` : own;
  list.setAttribute("role", options.role ?? "menu");
  list.setAttribute("data-anchored-panel", "");
  if (options.ariaLabel !== undefined) list.setAttribute("aria-label", options.ariaLabel);
  return list;
}

export interface DomMenuItemOptions {
  label: string;
  role?: "menuitem" | "menuitemcheckbox" | "menuitemradio" | "option";
  checked?: boolean;
  selected?: boolean;
  highlighted?: boolean;
  tabIndex?: number;
  keepFocus?: boolean;
  disabled?: boolean;
  className?: string;
  onPick?: (event: MouseEvent) => void;
}

export function createMenuItem(doc: Document, options: DomMenuItemOptions): HTMLButtonElement {
  const item = doc.createElement("button");
  item.type = "button";
  item.tabIndex = options.tabIndex ?? -1;
  item.className = options.className ? `${MENU_ITEM_CLASS} ${options.className}` : MENU_ITEM_CLASS;
  item.textContent = options.label;
  item.setAttribute("role", options.role ?? "menuitem");
  if (options.checked !== undefined) item.setAttribute("aria-checked", String(options.checked));
  if (options.selected !== undefined) item.setAttribute("aria-selected", String(options.selected));
  if (options.selected) item.setAttribute("data-selected", "");
  if (options.highlighted) item.setAttribute("data-highlighted", "");
  if (options.disabled) item.setAttribute("aria-disabled", "true");
  if (options.keepFocus) keepEditorFocus(item);
  if (options.onPick) {
    const onPick = options.onPick;
    item.addEventListener("click", (event) => {
      if (item.getAttribute("aria-disabled") === "true" || item.disabled) {
        event.preventDefault();
        return;
      }
      onPick(event);
    });
  }
  return item;
}
