const CONTROLS = "a[href], button, input, select, textarea, summary, [tabindex], [role='button']";

function wordsOf(element: Element): string {
  const named = element.getAttribute("aria-label") ?? element.textContent ?? "";
  const held = element.getAttribute("aria-disabled") === "true" || element.matches(":disabled");
  return `${element.tagName.toLowerCase()} "${named.trim()}"${held ? " held" : ""}`;
}

export function drawnIn(
  place: Element | null,
  ...views: readonly (Element | null)[]
): readonly string[] {
  if (place === null || views.includes(null)) throw new Error("the page draws no view");
  const drawn: string[] = [];
  const walk = (node: Node) => {
    if (node instanceof Element && views.includes(node)) return;
    if (node instanceof Text && node.data.trim() !== "") drawn.push(node.data.trim());
    if (node instanceof Element && node.matches(CONTROLS)) drawn.push(wordsOf(node));
    for (const child of node.childNodes) walk(child);
  };
  walk(place);
  return drawn;
}

export function drawnOutside(...views: readonly (Element | null)[]): readonly string[] {
  return drawnIn(document.body, ...views);
}

export function changedLines(before: readonly string[], now: readonly string[]) {
  const without = (from: readonly string[], lines: readonly string[]) => {
    const left = [...lines];
    return from.filter((line) => {
      const at = left.indexOf(line);
      if (at >= 0) left.splice(at, 1);
      return at < 0;
    });
  };
  return [
    ...without(before, now).map((line) => `gone: ${line}`),
    ...without(now, before).map((line) => `new: ${line}`),
  ];
}
