import type { RefObject } from "react";

import { moveTheScroll } from "../../doc/readers-place";
import { abortOnReaderAct } from "../reader-acts";

/** Holds share the page's anchoring switch: the last to end restores the first one's value. */
let runningHolds = 0;
let anchoringBeforeHolds = "";

/**
 * Holds `item`, the statement, the other row or the decision's line of the Spec view's tree
 * that a key or a press left the focus in, where it stands on screen while the page changes
 * around it: each time the page's size changes - a read drawing rows above it, a document
 * mounting beside the tree - and each time what stands on the page changes, what carries the
 * item, the page on the issue page, is scrolled by as far as the item has moved, so it stands
 * where it stood. A decision's line is held by its own box (`pressed-words.ts`'s
 * `DECISION_BOX`), not by the statement it stands under, so the line stays where the reader
 * focused it.
 *
 * The page's size alone does not say whether the item moved. Another session's one write that
 * adds a statement above the item and deletes one as tall below it leaves the body as tall as it
 * was, so no resize is seen, while the item stands a statement lower (open case 2b of
 * dispatch://INFRA-6968's design part 3.3; the architect's ruling,
 * dispatch://INFRA-6968/comment/37b74da9-a2ed-4bd5-8f13-da0d63ed0e72). So every change of the
 * page's elements, words and attributes is answered too, in the microtask after the task that
 * made it and before it is painted, as the reader's place in a document is kept
 * (`readers-place.ts`'s `keepTheReadersPlace`). A change that moved nothing above the item reads
 * a move of 0 and scrolls nothing.
 *
 * The hold reads the item's top after the act's placing. A key's hold starts at keyup, after
 * the browser has scrolled any focused link into view. For a press that takes focus in a
 * later task, the caller reads the top again once that focus has been drawn and placed.
 * Other scrolls do not change the target. If a correction is clamped at the end of the page,
 * the next change still corrects toward the original top.
 *
 * It does not bring the item on screen, as the outline's hold does (`IssueTree.tsx`'s
 * `holdOnScreen`): a key that moves the focus to an item places it by the page's rule as it moves
 * (`NodeRow.tsx`'s `useRowOnScreen`), and the reader pressed what they could see. That rule puts
 * an item taller than the screen at its top, so a hold that brought the item on screen would take
 * the page to the top of a long statement at `f` to a link deep in it, or at a press on a
 * decision's line under it: what the reader was reading would leave the screen.
 *
 * A reader's own act (`READER_ACTS`) ends the hold, and so does the focus having left the item,
 * which the first change after it finds: the hold then scrolls nothing and gives no focus back,
 * as a focus the reader did not move stays on the page's body (decision 645).
 * It ends whatever `held` held before and takes its place there, so one item is held at a time,
 * as the outline holds one row (`holdInPlaceOf`).
 */
export function holdWhereItStands(
  item: HTMLElement,
  held: RefObject<AbortController | undefined>
): (() => void) | undefined {
  held.current?.abort();
  const hold = abortOnReaderAct();
  held.current = hold;
  if (typeof ResizeObserver === "undefined") return undefined;
  let stood = item.getBoundingClientRect().top;
  // While the hold places the item, the browser must not anchor the viewport to another row.
  const page = document.documentElement.style;
  if (runningHolds++ === 0) {
    anchoringBeforeHolds = page.overflowAnchor;
    page.overflowAnchor = "none";
  }
  const correct = () => {
    if (!item.contains(document.activeElement)) {
      hold.abort();
      return;
    }
    const moved = item.getBoundingClientRect().top - stood;
    if (moved === 0) return;
    moveTheScroll(item, moved);
  };
  const grown = new ResizeObserver(correct);
  grown.observe(document.body);
  const changed = new MutationObserver(correct);
  changed.observe(document.body, {
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  hold.signal.addEventListener("abort", () => {
    grown.disconnect();
    changed.disconnect();
    if (--runningHolds === 0) page.overflowAnchor = anchoringBeforeHolds;
  });
  return () => {
    if (!hold.signal.aborted && item.contains(document.activeElement)) {
      stood = item.getBoundingClientRect().top;
    }
  };
}
