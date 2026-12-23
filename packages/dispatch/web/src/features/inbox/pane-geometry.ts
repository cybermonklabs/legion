import { foldAnchor } from "@legion/proof-editor/fold-anchor";

import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "../doc/block-id";
import { visibleTop } from "../doc/scroll-block";

export function blockElement(root: ParentNode, blockId: string): HTMLElement | null {
  return root.querySelector<HTMLElement>(`[${BLOCK_ID_ATTRIBUTE}="${CSS.escape(blockId)}"]`);
}

export function sectionHeadingId(root: HTMLElement, blockId: string): string | undefined {
  const blocks = [...root.querySelectorAll<HTMLElement>(BLOCK_ID_SELECTOR)];
  const at = blocks.findIndex((block) => block.dataset.blockId === blockId);
  for (let index = at - 1; index >= 0; index -= 1) {
    const block = blocks[index];
    if (/^H[1-6]$/.test(block.tagName)) {
      return block.dataset.blockId;
    }
  }
  return undefined;
}

export interface VisibleBox {
  readonly bottom: number;
  readonly height: number;
  readonly top: number;
}

export function visibleBox(column: HTMLElement): VisibleBox {
  const { bottom } = column.getBoundingClientRect();
  const top = visibleTop(column);
  return { bottom, height: bottom - top, top };
}

export function boxOf(
  content: HTMLElement,
  selector: string
): { readonly bottom: number; readonly top: number } | undefined {
  const spans = content.querySelectorAll(selector);
  if (spans.length === 0) {
    return undefined;
  }
  let top = Number.POSITIVE_INFINITY;
  let bottom = Number.NEGATIVE_INFINITY;
  for (const span of spans) {
    const rect = foldAnchor(span).getBoundingClientRect();
    top = Math.min(top, rect.top);
    bottom = Math.max(bottom, rect.bottom);
  }
  return { bottom, top };
}
