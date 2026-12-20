import type { MarkPlacement } from "../margin/useMarginItems";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "./block-id";
import { blockOffsets } from "./marks";

/** A block's own place moves the blocks after it by its border box, padding and border with its
 *  content, so that is the box each size is watched by. */
const BORDER_BOX: ResizeObserverOptions = { box: "border-box" };

/**
 * Every block's top below the editor's root, as `blockOffsets(root)` reads it, kept from one read
 * of every block to the next while nothing that could move a block has changed. A full read costs
 * a box read per block, thousands in a long document, and another reader's character moves none
 * of them unless it resizes its block.
 *
 * What can move a block, and what says so:
 *
 * - A block or the root changing size, which a block growing or shrinking does to every block
 *   after it: the size of the root and of every block is watched (`ResizeObserver`, border box).
 *   A block that grows while another shrinks by as much resizes both.
 * - A block added, removed, moved or given another id, any attribute given another value
 *   (including styles and margins), or changes to wrappers between blocks: the DOM observer
 *   invalidates them. An attribute written with the value it already held moves nothing.
 *   Character data inside a leaf block, and inline children of paragraphs and headings, reach
 *   other blocks only through their containing block's size. Those edits keep the offsets
 *   until the size observer reports that block's layout.
 * - Scrolling inside the editor, which moves what it scrolls (a `scroll` listener).
 * - The root's own top moving in the window - the page scrolled, or something above the editor
 *   changed - which `read` checks itself: a block with no box (one a hidden ancestor holds) reads
 *   at the window's top, so its offset follows the root's top, and a box read of a scrolled page
 *   can round differently.
 *
 * Sizes are known only once a frame has been laid out, after its animation frames have run:
 * `settle` asks for the next layout's report, and `laidOut` runs inside it, so the places it reads
 * are that frame's.
 */
export interface BlockPlaces {
  /** `blockOffsets(root)` as it reads now: read again where a change could have moved a block,
   *  else the places last read. */
  read(): ReadonlyMap<string, number>;
  /** How many times `read` has read every block. */
  readonly reads: number;
  /** Has the next layout reported: `laidOut` runs once the sizes of the frame now being drawn are
   *  known, or, where no report comes in that frame (an editor with no size), in the task after
   *  it, with every block read afresh. */
  settle(): void;
  /** Stops watching. */
  dispose(): void;
}

export interface BlockPlaceReports {
  /** The layout `settle` asked for has been reported: `read` answers for it. */
  laidOut(): void;
  /** A block may have moved: a DOM change that can move a block, reported whether or not a
   *  layout was asked for, or a change of a block's or the root's size while no layout was asked
   *  for. A size change in the layout `settle` asked for is reported by `laidOut`. */
  changed(): void;
}

/** Watches the blocks of `root`, the editor's root, from now until `dispose`. */
export function watchBlockPlaces(root: HTMLElement, reports: BlockPlaceReports): BlockPlaces {
  let kept: Map<string, number> | undefined;
  let keptRootTop = 0;
  let reads = 0;
  let settling = false;
  let fallback = 0;
  // The root is watched afresh at each `settle`, which reports its size whether or not it
  // changed, so a change of the root's size is told by its size itself.
  let rootWidth = -1;
  let rootHeight = -1;

  const forget = () => {
    kept = undefined;
  };
  const answer = () => {
    settling = false;
    window.clearTimeout(fallback);
    reports.laidOut();
  };

  const sizes = new ResizeObserver((entries) => {
    let moved = false;
    for (const entry of entries) {
      if (entry.target === root) {
        const [size] = entry.borderBoxSize;
        if (size.inlineSize === rootWidth && size.blockSize === rootHeight) continue;
        rootWidth = size.inlineSize;
        rootHeight = size.blockSize;
      }
      moved = true;
    }
    if (moved) forget();
    if (settling) answer();
    else if (moved) reports.changed();
  });
  // A block is watched only while the root holds it. A subtree taken out of the root is still
  // recorded until the removal's record is handed over, so a block given an id after its removal
  // would otherwise be watched again outside the root, where its size moves none of its blocks.
  const watch = (block: Element) => {
    if (root.contains(block)) sizes.observe(block, BORDER_BOX);
  };
  const unwatch = (block: Element) => sizes.unobserve(block);
  sizes.observe(root, BORDER_BOX);
  for (const block of root.querySelectorAll(BLOCK_ID_SELECTOR)) watch(block);

  const noteChanges = (records: readonly MutationRecord[]) => {
    let moved = false;
    for (const record of records) {
      if (unchangedAttribute(record)) continue;
      for (const node of record.removedNodes) moved = eachBlock(node, unwatch) || moved;
      for (const node of record.addedNodes) moved = eachBlock(node, watch) || moved;
      if (record.attributeName === BLOCK_ID_ATTRIBUTE) {
        const element = record.target as Element;
        if (element.matches(BLOCK_ID_SELECTOR)) watch(element);
        else unwatch(element);
        moved = true;
      }
      moved ||= !insideLeafBlock(root, record);
    }
    if (moved) {
      forget();
      reports.changed();
    }
  };
  const structure = new MutationObserver(noteChanges);
  structure.observe(root, {
    attributes: true,
    // The value each attribute record replaced, which tells a write of the same value apart.
    attributeOldValue: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  root.addEventListener("scroll", forget, { capture: true, passive: true });

  return {
    read() {
      // A change made in this task has not reached the observer's callback yet.
      noteChanges(structure.takeRecords());
      const rootTop = root.getBoundingClientRect().top;
      if (kept === undefined || rootTop !== keptRootTop) {
        kept = blockOffsets(root);
        keptRootTop = rootTop;
        reads += 1;
      }
      return kept;
    },
    get reads() {
      return reads;
    },
    settle() {
      if (settling) return;
      settling = true;
      // A target observed afresh is reported at the next layout whatever its size did, after
      // every block that layout resized: the observer reports all its targets at once.
      sizes.unobserve(root);
      sizes.observe(root, BORDER_BOX);
      fallback = window.setTimeout(() => {
        forget();
        answer();
      }, 0);
    },
    dispose() {
      settling = false;
      window.clearTimeout(fallback);
      sizes.disconnect();
      structure.disconnect();
      root.removeEventListener("scroll", forget, { capture: true });
      forget();
    },
  };
}

/** Hands `visit` `node` where it is a block and every block inside it, and answers whether there
 *  was any. */
function eachBlock(node: Node, visit: (block: Element) => void): boolean {
  if (node.nodeType !== Node.ELEMENT_NODE) return false;
  const element = node as Element;
  const inside = element.querySelectorAll(BLOCK_ID_SELECTOR);
  const isBlock = element.matches(BLOCK_ID_SELECTOR);
  if (isBlock) visit(element);
  for (const block of inside) visit(block);
  return isBlock || inside.length > 0;
}

/** Whether `record` wrote an attribute with the value it holds now, which moves nothing: the
 *  editor writes its root's class again at each transaction, most often the class it holds. Each
 *  record of a batch is held against the value now, so a value changed and put back within the
 *  batch is still a change, by the record whose old value is the one between. */
function unchangedAttribute(record: MutationRecord): boolean {
  const { attributeName, attributeNamespace, oldValue, target, type } = record;
  if (type !== "attributes" || attributeName === null) return false;
  return oldValue === (target as Element).getAttributeNS(attributeNamespace, attributeName);
}

/** Text changes inside a leaf block affect other blocks through its border box. Paragraphs and
 *  headings contain only inline content in the editor schema, so replacing that content has
 *  the same rule. Other node views can have wrappers with collapsing margins: keep their
 *  child-list changes conservative. Attribute changes always invalidate, regardless of target. */
function insideLeafBlock(root: HTMLElement, record: MutationRecord): boolean {
  if (record.type === "attributes") return false;
  const { target } = record;
  const element =
    target.nodeType === Node.ELEMENT_NODE ? (target as Element) : target.parentElement;
  const block = element === null ? null : element.closest(BLOCK_ID_SELECTOR);
  if (block === null || !root.contains(block) || block.querySelector(BLOCK_ID_SELECTOR) !== null) {
    return false;
  }
  return record.type === "characterData" || block.matches("p,h1,h2,h3,h4,h5,h6");
}

/** What one report of the editor's placements hands `window.__dispatchPlacementReport`, where a
 *  browser check set one before the page loaded (`e2e/block-places.e2e.ts`). */
export interface PlacementReport {
  /** The block placements the margin was given. */
  readonly blocks: ReadonlyMap<string, MarkPlacement>;
  /** The mark placements the margin was given. */
  readonly marks: ReadonlyMap<string, MarkPlacement>;
  /** Whether this report read every block, rather than the places kept from the last read. */
  readonly readBlocks: boolean;
  /** How long the report took, in milliseconds. */
  readonly ms: number;
  /** The placements of a read of every block and mark of the page as it is when called:
   *  `blockOffsets` and the editor's `markOffsets`, with no place kept. */
  fullRead(): {
    blocks: Map<string, MarkPlacement>;
    marks: Map<string, MarkPlacement>;
  };
}

declare global {
  interface Window {
    /** Set before the page loads, it receives each report of the editor's placements to the
     *  margin. Unset in production, where a report costs nothing for it. */
    __dispatchPlacementReport?: (report: PlacementReport) => void;
  }
}
