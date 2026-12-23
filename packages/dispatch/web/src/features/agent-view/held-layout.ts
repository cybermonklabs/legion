import { createContext, type RefObject, useContext, useLayoutEffect } from "react";

import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { HELD_LAYOUT_ATTRIBUTE } from "./readers-line";
import { ReasoningThread } from "./reasoning-body";

const FRAME_TARGET_MS = 8;

const MOST_PER_FRAME = 64;

/** `data-[held-layout]` is `HELD_LAYOUT_ATTRIBUTE`, written whole as Tailwind reads a class. */
export const HELD_BOX = "[content-visibility:auto] data-[held-layout]:[content-visibility:visible]";

export interface HeldLayouts {
  add(box: HTMLElement): () => void;
  inFront(front: boolean): void;
}

function offScreen(box: HTMLElement): number {
  const { bottom, top } = box.getBoundingClientRect();
  return top > window.innerHeight ? top - window.innerHeight : Math.max(0, -bottom);
}

export function heldLayouts(): HeldLayouts {
  // The frame that lands a page of earlier turns lays none of them out.
  const drawn = new Set<HTMLElement>();
  const waiting = new Set<HTMLElement>();
  // Ordered again only once boxes join or the reader's scroll moved the page: ordering reads
  // every box's place.
  let order: HTMLElement[] = [];
  let ordered = true;
  let laidOut: HTMLElement[] = [];
  let perFrame = 4;
  // The least a frame of the layout ahead took since boxes last joined the thread: the thread's
  // own layout, which costs more with each page that joins it.
  let leastTook = Number.POSITIVE_INFINITY;
  let front = false;
  let frame: number | undefined;
  let scrollEnds: (() => void) | undefined;
  const added = new Set<HTMLElement>();
  const changes = new MutationObserver((records) => {
    for (const { target } of records) {
      let box: Node | null = target;
      while (box !== null && !(box instanceof HTMLElement && added.has(box))) box = box.parentNode;
      if (box instanceof HTMLElement && !waiting.has(box)) drawn.add(box);
    }
    next();
  });

  const next = () => {
    if (!front || frame !== undefined || scrollEnds !== undefined) return;
    if (drawn.size + waiting.size + laidOut.length > 0) frame = requestAnimationFrame(step);
  };

  const step = () => {
    frame = undefined;
    for (const box of laidOut) box.removeAttribute(HELD_LAYOUT_ATTRIBUTE);
    laidOut = [];
    if (!front) return;
    if (theReaderIsScrolling()) {
      ordered = false;
      scrollEnds = watchTheReadersScroll(() => {
        scrollEnds?.();
        scrollEnds = undefined;
        next();
      });
      return;
    }
    if (!ordered) {
      const off = new Map([...waiting].map((box) => [box, offScreen(box)]));
      order = [...waiting].sort((one, other) => (off.get(other) ?? 0) - (off.get(one) ?? 0));
      ordered = true;
    }
    const started = performance.now();
    while (order.length > 0 && laidOut.length < perFrame) {
      const box = order.pop();
      if (box === undefined || !waiting.delete(box)) continue;
      box.setAttribute(HELD_LAYOUT_ATTRIBUTE, "");
      laidOut.push(box);
    }
    if (laidOut.length > 0) {
      // A read, so the boxes lay out now and their time is this frame's.
      laidOut[0]?.getBoundingClientRect();
      const took = performance.now() - started;
      leastTook = Math.min(leastTook, took);
      const boxesTook = took - leastTook;
      if (boxesTook < FRAME_TARGET_MS) perFrame = Math.min(MOST_PER_FRAME, perFrame * 2);
      else if (boxesTook > 2 * FRAME_TARGET_MS) perFrame = Math.max(1, Math.floor(perFrame / 2));
    }
    if (drawn.size > 0) {
      for (const box of drawn) waiting.add(box);
      drawn.clear();
      ordered = false;
    }
    next();
  };

  return {
    add: (box) => {
      added.add(box);
      drawn.add(box);
      leastTook = Number.POSITIVE_INFINITY;
      changes.observe(box, {
        attributeFilter: ["hidden", "style"],
        characterData: true,
        childList: true,
        subtree: true,
      });
      next();
      return () => {
        added.delete(box);
        drawn.delete(box);
        waiting.delete(box);
      };
    },
    inFront: (inFront) => {
      front = inFront;
      next();
    },
  };
}

const NO_LAYOUTS: HeldLayouts = { add: () => () => {}, inFront: () => {} };

export const LaidOutAhead = createContext<HeldLayouts>(NO_LAYOUTS);

export function useLaidOutAhead(root: RefObject<HTMLElement | null>): void {
  const layouts = useContext(LaidOutAhead);
  const { width } = useContext(ReasoningThread);
  useLayoutEffect(() => {
    const box = root.current;
    if (width === null) return;
    if (box === null) throw new Error("a held turn drew no box to lay out");
    return layouts.add(box);
  }, [layouts, root, width]);
}
