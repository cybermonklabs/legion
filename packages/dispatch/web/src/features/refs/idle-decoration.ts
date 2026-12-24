/** Replacing this source would interrupt focus or a selection the reader is using. */
export function decorationWouldInterrupt(element: HTMLElement): boolean {
  const document = element.ownerDocument;
  if (element.contains(document.activeElement)) return true;
  const selection = document.getSelection();
  if (selection === null || selection.isCollapsed) return false;
  for (let index = 0; index < selection.rangeCount; index++) {
    if (selection.getRangeAt(index).intersectsNode(element)) return true;
  }
  return false;
}
