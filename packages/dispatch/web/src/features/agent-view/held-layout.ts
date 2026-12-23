import { createContext, type RefObject, useContext, useLayoutEffect } from "react";

import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { HELD_LAYOUT_ATTRIBUTE } from "./readers-line";
import { ReasoningThread } from "./reasoning-body";

/**
 * The layout of each held turn's words ahead of the reader. A held turn's box stands at its
 * estimate while the browser skips its words' layout far from the screen (`HELD_BOX`), so a page
 * of earlier turns lands with none of theirs laid out, and takes its words' own height once they
 * are laid out. A scroll of the reader's can bring a box from far off onto the screen in one
 * frame, where the browser lays it out, and the follow hook writes nothing while that scroll may
 * still be moving the page (`theReaderIsScrolling`), so a box laid out then above the words they
 * read would move those words by however far its estimate was off, until the scroll ends. So each
 * box is laid out once before a scroll can bring it near, at the thread's width: from the frame
 * after it is drawn, the nearest the screen first, a few each frame in which the reader's own
 * scroll is not moving the page, as many as keep what they add to the frame's work near
 * `FRAME_TARGET_MS`. The follow hook holds the reader's place across each in the task it is laid
 * out in (`HELD_LAYOUT_ATTRIBUTE`), and the box keeps the height it took when the browser skips
 * its words again (`contain-intrinsic-size: auto`), which goes on skipping the style, layout and
 * paint of a box far from the screen at each later change of the page. That kept height is stale
 * once the box's estimate or what it draws changes, as its words do or a run it holds folds, so
 * such a box is laid out again. A thread behind the one in front lays nothing out: the shell lays
 * it out at a width no reader reads it at.
 */

/** What the boxes a frame lays out add to that frame's work, over the thread's own layout around
 *  them: the count doubles while they add less and halves once they add more than twice as much.
 *  The thread's own layout after a box costs most of a frame's work in a long thread, and about
 *  the same after one box as after several, so it is counted as the least any frame of the layout
 *  ahead has taken, and a long thread lays out several boxes a frame, however slow its own layout
 *  is. */
const FRAME_TARGET_MS = 8;

/** The most boxes one frame lays out. */
const MOST_PER_FRAME = 64;

/** The box a held turn draws its words in: skipped far from the screen, and laid out while it
 *  carries `HELD_LAYOUT_ATTRIBUTE`, which the class names as Tailwind reads it. */
export const HELD_BOX = "[content-visibility:auto] data-[held-layout]:[content-visibility:visible]";

/** The held boxes of one thread, laid out ahead of the reader. */
export interface HeldLayouts {
  /** Lays the held box `box` out once, unless the function it answers is called first. */
  add(box: HTMLElement): () => void;
  /** Whether the thread is the one in front, which alone lays its boxes out. */
  inFront(front: boolean): void;
}

/** How far `box` stands from the screen, in px: none where it is on it. */
function offScreen(box: HTMLElement): number {
  const { bottom, top } = box.getBoundingClientRect();
  return top > window.innerHeight ? top - window.innerHeight : Math.max(0, -bottom);
}

/** The held boxes of a thread, for the thread's life. */
export function heldLayouts(): HeldLayouts {
  // Boxes drawn since the last frame, which the next frame passes on to `waiting`: the frame that
  // lands a page of earlier turns lays none of them out.
  const drawn = new Set<HTMLElement>();
  const waiting = new Set<HTMLElement>();
  // `waiting` the farthest from the screen first, as the boxes stood when last ordered: again
  // once boxes join them or a scroll of the reader's has moved the page, not at every frame,
  // since ordering reads every box's place.
  let order: HTMLElement[] = [];
  let ordered = true;
  // The boxes laid out in the last frame, whose height the browser took for them as it drew it.
  let laidOut: HTMLElement[] = [];
  // How many boxes a frame lays out, and the least a frame of them has taken (`FRAME_TARGET_MS`).
  let perFrame = 4;
  let leastTook = Number.POSITIVE_INFINITY;
  let front = false;
  let frame: number | undefined;
  let scrollEnds: (() => void) | undefined;
  // Every box added and not taken away, and the changes to them that stale their kept heights.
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
      // A read, so the boxes are laid out now and their time is this frame's.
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

/** Outside a thread nothing is laid out ahead. */
const NO_LAYOUTS: HeldLayouts = { add: () => () => {}, inFront: () => {} };

export const LaidOutAhead = createContext<HeldLayouts>(NO_LAYOUTS);

/** Lays the held turn's box `root` out ahead of the reader, again at each new width of the
 *  thread's column and whenever its estimate or what it draws changes (`heldLayouts`); none before
 *  a width is measured, which the box is drawn at already. */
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
