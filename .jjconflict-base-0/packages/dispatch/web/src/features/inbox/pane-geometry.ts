/**
 * Where the reading column's document stands: a block by its id, the heading its section starts
 * at, the part of the column that counts as in view, and the box of what the column was opened
 * for. The column's placement (`PaneDocument.tsx`), the turn it keeps (`early-thread.tsx`) and a
 * retired document's text (`early-decision.tsx`) all measure through these.
 */

import { foldAnchor } from "@legion/proof-editor/fold-anchor";

import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "../doc/block-id";
import { visibleTop } from "../doc/scroll-block";

export function blockElement(root: ParentNode, blockId: string): HTMLElement | null {
  return root.querySelector<HTMLElement>(`[${BLOCK_ID_ATTRIBUTE}="${CSS.escape(blockId)}"]`);
}

/**
 * The heading the question's section starts at: the nearest heading of any level before the
 * question's block. The plan reads it off the loaded ProseMirror document; a pane holds no
 * editor handle, so it reads the blocks the editor drew under the document's own `root`, which
 * stand in the same order. A block before any heading has no section, and the column then
 * scrolls to the top and draws no bar.
 */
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

/** The part of the column that counts as in view: from its visible top (`visibleTop`), under the
 *  band its scroll padding keeps clear for the phone's strip, to its foot. */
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

/** Where what the column was opened for - a comment's own mark, or a decision's card - stands on
 *  the screen, or nothing where the document draws none of it. The editor draws a mark as one
 *  span for each run of its text, so a range across a link or an emphasis is several spans, and
 *  the box measured is the box of all of them. */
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
    // A mark a fold hides is brought into view at its fold.
    const rect = foldAnchor(span).getBoundingClientRect();
    top = Math.min(top, rect.top);
    bottom = Math.max(bottom, rect.bottom);
  }
  return { bottom, top };
}
