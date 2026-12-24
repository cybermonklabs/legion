import type { MarkPlacement } from "../margin/useMarginItems";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "./block-id";
import { blockOffsets } from "./marks";

const BORDER_BOX: ResizeObserverOptions = { box: "border-box" };

export interface BlockPlaces {
  read(): ReadonlyMap<string, number>;
  readonly reads: number;
  settle(): void;
  dispose(): void;
}

export interface BlockPlaceReports {
  laidOut(): void;
  changed(): void;
}

export function watchBlockPlaces(root: HTMLElement, reports: BlockPlaceReports): BlockPlaces {
  let kept: Map<string, number> | undefined;
  let keptRootTop = 0;
  let reads = 0;
  let settling = false;
  let fallbackFrame = 0;
  let fallback = 0;
  let rootWidth = -1;
  let rootHeight = -1;

  const forget = () => {
    kept = undefined;
  };
  const cancelFallback = () => {
    window.cancelAnimationFrame(fallbackFrame);
    window.clearTimeout(fallback);
  };
  const answer = () => {
    settling = false;
    cancelFallback();
    reports.laidOut();
  };
  const waitForReport = () => {
    fallbackFrame = window.requestAnimationFrame(() => {
      fallback = window.setTimeout(() => {
        const sized = rootWidth > 0 || rootHeight > 0;
        if (sized && root.checkVisibility?.({ contentVisibilityAuto: true }) !== false) {
          waitForReport();
          return;
        }
        if (!sized) forget();
        answer();
      }, 0);
    });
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
    attributeOldValue: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  root.addEventListener("scroll", forget, { capture: true, passive: true });

  return {
    read() {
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
      sizes.unobserve(root);
      sizes.observe(root, BORDER_BOX);
      waitForReport();
    },
    dispose() {
      settling = false;
      cancelFallback();
      sizes.disconnect();
      structure.disconnect();
      root.removeEventListener("scroll", forget, { capture: true });
      forget();
    },
  };
}

function eachBlock(node: Node, visit: (block: Element) => void): boolean {
  if (node.nodeType !== Node.ELEMENT_NODE) return false;
  const element = node as Element;
  const inside = element.querySelectorAll(BLOCK_ID_SELECTOR);
  const isBlock = element.matches(BLOCK_ID_SELECTOR);
  if (isBlock) visit(element);
  for (const block of inside) visit(block);
  return isBlock || inside.length > 0;
}

function unchangedAttribute(record: MutationRecord): boolean {
  const { attributeName, attributeNamespace, oldValue, target, type } = record;
  if (type !== "attributes" || attributeName === null) return false;
  return oldValue === (target as Element).getAttributeNS(attributeNamespace, attributeName);
}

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

export interface PlacementReport {
  readonly blocks: ReadonlyMap<string, MarkPlacement>;
  readonly marks: ReadonlyMap<string, MarkPlacement>;
  readonly readBlocks: boolean;
  readonly ms: number;
  fullRead(): {
    blocks: Map<string, MarkPlacement>;
    marks: Map<string, MarkPlacement>;
  };
}

declare global {
  interface Window {
    __dispatchPlacementReport?: (report: PlacementReport) => void;
  }
}
