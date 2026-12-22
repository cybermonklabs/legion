import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { foldAnchor, OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";

import type { MarkPlacement } from "../margin/useMarginItems";
import { BLOCK_ID_SELECTOR } from "./block-id";

const recordMarkTypes = ["proofComment", "proofSuggestion", "dispatchAsk"] as const;

type SelectionBarKind = "comment" | "suggest" | "ask";

export function markPlacements(
  doc: ProseMirrorNode,
  offsets: ReadonlyMap<string, number>
): Map<string, MarkPlacement> {
  const placements = new Map<string, MarkPlacement>();
  // A mark is placed only where an offset was measured for it, so none measured places none.
  if (offsets.size === 0) return placements;
  doc.descendants((node, pos) => {
    if (!node.isText) {
      return true;
    }
    for (const mark of node.marks) {
      if (
        recordMarkTypes.includes(mark.type.name as (typeof recordMarkTypes)[number]) &&
        typeof mark.attrs.id === "string" &&
        !placements.has(mark.attrs.id)
      ) {
        const top = offsets.get(mark.attrs.id);
        if (top !== undefined) {
          placements.set(mark.attrs.id, { pos, top });
        }
      }
    }
    return true;
  });
  return placements;
}

/** The top of each block under `root`, by its block ID, from `root`'s top. A block inside a fold
 *  takes its fold's place, the top of the outermost hidden block that holds it (`foldAnchor`),
 *  and each fold's box is read once: reading the box of a block the fold hides would make the
 *  browser lay out the hidden content, and would place the block over the visible blocks below
 *  the fold. */
export function blockOffsets(root: HTMLElement): Map<string, number> {
  const offsets = new Map<string, number>();
  const foldTops = new Map<Element, number>();
  const rootTop = root.getBoundingClientRect().top;
  for (const block of root.querySelectorAll<HTMLElement>(BLOCK_ID_SELECTOR)) {
    const blockId = block.dataset.blockId;
    if (blockId === undefined || offsets.has(blockId)) {
      continue;
    }
    const anchor = foldAnchor(block);
    if (!anchor.hasAttribute(OUTLINE_HIDDEN_ATTR)) {
      offsets.set(blockId, block.getBoundingClientRect().top - rootTop);
      continue;
    }
    let top = foldTops.get(anchor);
    if (top === undefined) {
      top = anchor.getBoundingClientRect().top - rootTop;
      foldTops.set(anchor, top);
    }
    offsets.set(blockId, top);
  }
  return offsets;
}

export function blockPlacements(
  doc: ProseMirrorNode,
  offsets: ReadonlyMap<string, number>
): Map<string, MarkPlacement> {
  const placements = new Map<string, MarkPlacement>();
  doc.descendants((node, pos) => {
    const blockId = node.attrs.blockId;
    if (typeof blockId === "string" && !placements.has(blockId)) {
      const top = offsets.get(blockId);
      if (top !== undefined) {
        placements.set(blockId, { pos, top });
      }
    }
    return true;
  });
  return placements;
}

export function composerKindFor(kind: SelectionBarKind): "comment" | "suggestion" | "ask" {
  if (kind === "suggest") {
    return "suggestion";
  }
  return kind;
}

export function selectionBarKindFor(kind: "comment" | "suggestion" | "ask"): SelectionBarKind {
  return kind === "suggestion" ? "suggest" : kind;
}
