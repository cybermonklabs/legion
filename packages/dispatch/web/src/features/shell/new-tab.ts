export const OPEN_NEW_TAB_ACTION = "search.open-new-tab";

export function openInNewTab(href: string): void {
  window.open(href, "_blank", "noopener");
}
