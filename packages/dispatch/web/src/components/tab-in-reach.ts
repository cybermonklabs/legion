import { tabButtonId } from "./Tabs";

export const MENU_BUTTON = "[data-tabs-menu]";

export function tabInReach(idPrefix: string, id: string): HTMLElement | null {
  const tab = document.getElementById(tabButtonId(idPrefix, id));
  if (tab?.closest("[inert]") == null) return tab;
  const row = tab.closest('[role="tablist"]')?.parentElement;
  return row?.querySelector<HTMLElement>(MENU_BUTTON) ?? null;
}
