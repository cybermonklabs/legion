import { foldAnchor } from "@legion/proof-editor/fold-anchor";

import { BLOCK_ID_ATTRIBUTE } from "./block-id";
import { moveTheBox } from "./readers-place";
import { refocusWhenSettled } from "./refocus-when-settled";

export const STUCK_LINE_SELECTOR = "[data-pane-stuck-line]";

export function coveredTop(container: HTMLElement): number {
  return Array.from(container.querySelectorAll(STUCK_LINE_SELECTOR)).reduce(
    (room, line) => room + line.getBoundingClientRect().height,
    Number.parseFloat(getComputedStyle(container).scrollPaddingTop) || 0
  );
}

export function scrollElementToTop(element: Element, container: HTMLElement): void {
  moveTheBox(
    container,
    foldAnchor(element).getBoundingClientRect().top -
      container.getBoundingClientRect().top -
      coveredTop(container)
  );
}

let disposeRerun: (() => void) | undefined;

export function cancelBlockScroll(): void {
  disposeRerun?.();
  disposeRerun = undefined;
}

export function scrollBlockToTop(
  blockId: string,
  container: HTMLElement,
  drawn?: HTMLElement
): boolean {
  cancelBlockScroll();
  const selector = `[${BLOCK_ID_ATTRIBUTE}="${CSS.escape(blockId)}"]`;
  if (container.querySelector(selector) === null) {
    return false;
  }
  const placeTheBlock = () => {
    const block = container.querySelector(selector);
    if (block === null) {
      return;
    }
    scrollElementToTop(block, container);
  };
  placeTheBlock();
  disposeRerun = refocusWhenSettled(placeTheBlock, drawn);
  return true;
}
