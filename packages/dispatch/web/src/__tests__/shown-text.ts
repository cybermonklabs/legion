export function shownText(element: Element): string {
  const shown = element.cloneNode(true) as Element;
  for (const hidden of shown.querySelectorAll(".sr-only")) hidden.remove();
  return shown.textContent ?? "";
}
