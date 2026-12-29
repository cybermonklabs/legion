import { foldAnchor } from "@legion/proof-editor/fold-anchor";

import { BLOCK_ID_ATTRIBUTE } from "./block-id";
import { moveTheBox } from "./readers-place";
import { refocusWhenSettled } from "./refocus-when-settled";

/** The pane's head line (`features/inbox/pane-item-nav.tsx`) stands over the column's top edge. */
const PANE_HEAD_LINE = "[data-pane-head-line]";

function stuckHeadRoom(container: HTMLElement): number {
  const line = container.querySelector(PANE_HEAD_LINE);
  return line === null ? 0 : line.getBoundingClientRect().height;
}

export function scrollElementToTop(element: Element, container: HTMLElement): void {
  moveTheBox(
    container,
    foldAnchor(element).getBoundingClientRect().top -
      container.getBoundingClientRect().top -
      stuckHeadRoom(container)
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
