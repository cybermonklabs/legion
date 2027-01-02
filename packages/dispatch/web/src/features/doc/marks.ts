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

export function blockOffsets(root: HTMLElement): Map<string, number> {
  const offsets = new Map<string, number>();
  const foldTops = new Map<Element, number>();
  const rootTop = root.getBoundingClientRect().top;
  const hasHiddenRows =
    root.querySelector("[data-markdown-table-active], [data-markdown-table-first-page]") !== null;
  for (const block of root.querySelectorAll<HTMLElement>(BLOCK_ID_SELECTOR)) {
    const blockId = block.dataset.blockId;
    if (blockId === undefined || offsets.has(blockId)) {
      continue;
    }
    const hiddenRow = hasHiddenRows
      ? block.closest(
          "[data-markdown-table-active] [data-markdown-table-content] > tr:not(:first-child), " +
            "[data-markdown-table-first-page] [data-markdown-table-content] > tr:nth-child(n + 52)"
        )
      : null;
    const frame = hiddenRow?.closest<HTMLElement>("[data-markdown-table-frame]");
    const anchor = foldAnchor(frame ?? block);
    if (frame === undefined && !anchor.hasAttribute(OUTLINE_HIDDEN_ATTR)) {
      offsets.set(blockId, anchor.getBoundingClientRect().top - rootTop);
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
