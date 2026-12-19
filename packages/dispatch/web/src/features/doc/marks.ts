import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { foldAnchor, OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";

import type { MarkPlacement } from "../margin/useMarginItems";
import { BLOCK_ID_SELECTOR } from "./block-id";

const recordMarkTypes = ["proofComment", "proofSuggestion", "dispatchAsk"] as const;

type SelectionBarKind = "comment" | "suggest" | "ask";

/** Where each record mark the editor measured stands: its first text's position and offset, and
 *  the ids of the top-level blocks from the first that holds its text to the last, in document
 *  order - the blocks Dispatch requires a reject of a suggestion to be held to, an empty
 *  paragraph between two runs of it among them, since the browser's mark runs across it. Where a
 *  block in that range carries no id, the mark names none (`blocks` undefined), since a list of
 *  them would leave that block out. */
export function markPlacements(
  doc: ProseMirrorNode,
  offsets: ReadonlyMap<string, number>
): Map<string, MarkPlacement> {
  const placements = new Map<string, MarkPlacement>();
  // A mark is placed only where an offset was measured for it, so none measured places none.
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
  // CONTROL c-held/marks-blocks: markPlacements without its `blocks` recording. Gate: a document
  // whose last block has no id, which only the names-the-blocks row draws.
  const lastHasNoId = typeof doc.child(doc.childCount - 1).attrs.blockId !== "string";
  for (const [id, { first, last }] of extents) {
    const placed = placements.get(id);
    const named: string[] = [];
    for (let index = first; index <= last; index += 1) {
      // CONTROL c-held/marks-empty: markPlacements naming only the blocks that hold the mark's
      // text. Gate: an empty block inside the mark's range, which only the empty-paragraph row
      // draws.
      if (doc.child(index).childCount === 0) continue;
      const block = doc.child(index).attrs.blockId;
      if (typeof block !== "string") break;
      named.push(block);
    }
    const skipped = named.length < last - first + 1;
    const emptyInside = Array.from({ length: last - first + 1 }, (_, offset) =>
      doc.child(first + offset)
    ).some((block) => block.childCount === 0);
    if (placed !== undefined && !lastHasNoId && (!skipped || emptyInside)) {
      placements.set(id, { ...placed, blocks: named });
    }
  }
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
