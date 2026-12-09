/**
 * Whether the screen draws `element`: neither it nor an element around it is `sr-only`, and no
 * parent clips it as `sr-only` does through an arbitrary variant over the children it selects
 * (`[&>p:last-child]:sr-only`), as Tailwind's CSS does in the browser. The test DOM loads no
 * stylesheet, so a clip is read from the classes that make it.
 */
export function drawnOnScreen(element: Element): boolean {
  for (let node: Element | null = element; node !== null; node = node.parentElement) {
    if (node.classList.contains("sr-only")) return false;
    for (const name of node.parentElement?.classList ?? []) {
      const children = /^\[&>(.+)\]:sr-only$/u.exec(name)?.[1];
      if (children !== undefined && node.matches(children.replaceAll("_", " "))) return false;
    }
  }
  return true;
}
