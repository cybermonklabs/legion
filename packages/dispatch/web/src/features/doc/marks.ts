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
  const extents = new Map<string, { first: number; last: number }>();
  doc.descendants((node, pos) => {
    if (!node.isText) {
      return true;
    }
    for (const mark of node.marks) {
      const id = mark.attrs.id;
      if (
        !recordMarkTypes.includes(mark.type.name as (typeof recordMarkTypes)[number]) ||
        typeof id !== "string"
      ) {
        continue;
      }
      const top = offsets.get(id);
      if (top === undefined) continue;
      if (!placements.has(id)) placements.set(id, { pos, top });
      const index = doc.resolve(pos).index(0);
      const extent = extents.get(id);
      extents.set(id, { first: extent?.first ?? index, last: index });
    }
    return true;
  });
  for (const [id, { first, last }] of extents) {
    const placed = placements.get(id);
    const named: string[] = [];
    for (let index = first; index <= last; index += 1) {
      const block = doc.child(index).attrs.blockId;
      if (typeof block !== "string") break;
      named.push(block);
    }
    if (placed !== undefined && named.length === last - first + 1) {
      placements.set(id, { ...placed, blocks: named });
    }
  }
  return placements;
}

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
