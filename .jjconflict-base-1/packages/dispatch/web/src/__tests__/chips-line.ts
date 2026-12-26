import { spyOn } from "bun:test";

import { CONTROL, controlIn } from "../components/control-names";

export function controlBar(what: string, root: ParentNode = document): HTMLElement {
  const found = controlIn(root, CONTROL.controlRow);
  if (found === null) throw new Error(`${what} draws no control bar`);
  return found;
}

export function withCss(css: string): () => void {
  const style = document.createElement("style");
  style.textContent = css;
  document.head.appendChild(style);
  return () => style.remove();
}

export function wordsOf(element: Element): string {
  return (element.textContent ?? "").replace(/[×↗]/g, "");
}

const MORE_WIDTH = 60;

export function layOutLine(
  room: { readonly width: number },
  widths: Readonly<Record<string, number>>,
  bar: { readonly width: number } = { width: 0 }
): () => void {
  const removeCss = withCss(".gap-2{column-gap:8px}");
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.getAttribute("data-control") === CONTROL.controlRow) {
      return new DOMRect(0, 0, bar.width, 44);
    }
    const words = wordsOf(this);
    let width = widths[words] ?? 0;
    if (this.firstElementChild?.hasAttribute("data-chip-strip") === true) width = room.width;
    else if (/^\+\d+ more$/.test(words)) width = MORE_WIDTH;
    return new DOMRect(0, 0, width, 44);
  });
  return () => {
    boxes.mockRestore();
    removeCss();
  };
}

export function layOutBar(bar: { readonly width: number }): () => void {
  return layOutLine({ width: 0 }, {}, bar);
}
