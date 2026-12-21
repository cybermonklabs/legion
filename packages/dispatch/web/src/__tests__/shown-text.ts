/** What `element` draws on screen: its text without the lines it keeps off screen (`sr-only`),
 *  such as the line of Send's own that says its reason before any press (`RefusableButton`).
 *  It reads a copy of `element`, so the element itself keeps those lines. */
export function shownText(element: Element): string {
  const shown = element.cloneNode(true) as Element;
  for (const hidden of shown.querySelectorAll(".sr-only")) hidden.remove();
  return shown.textContent ?? "";
}
