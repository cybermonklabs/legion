export function isPlainClick(event: MouseEvent): boolean {
  return event.button === 0 && !event.altKey && !event.ctrlKey && !event.metaKey && !event.shiftKey;
}

export function opensInThisTab(anchor: HTMLAnchorElement): boolean {
  return (anchor.target === "" || anchor.target === "_self") && !anchor.hasAttribute("download");
}
