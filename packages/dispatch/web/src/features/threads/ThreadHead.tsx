import type { ReactNode } from "react";

import { dsGhostControl, OrderIcon } from "../../components/design-controls";
import { usePageWords } from "../../components/tooltips";
import { pageQuietText } from "../../theme/shell-classes";
import { repliesWord } from "../ask-body/ask-body-words";
import { THREAD_ORDER_LABELS, type ThreadOrder } from "./thread-order";

/**
 * The head of a thread, wherever a thread is drawn: "N replies" and the control that turns the
 * reader's order over (dispatch://INFRA-6758; the design's Part 2, 9.2 row 8). A reply thread and
 * an agent message thread in the Inbox's reading column draw this same head, "by the same order
 * and fold rule as an ask" (10.3 row 2), so every thread of the app reads one way.
 *
 * The order control stands beside "N replies", not at the far end of the head: at 3840 px the two
 * stood 2,282 px apart (CR-9). A thread with no replies draws no head: there is nothing to count
 * and no order to turn over. A thread of one reply draws its count alone: one reply has no order
 * to turn over, so the control stands from two replies.
 *
 * Each label carries the page's mark itself, not the line around them: a mark on a box that holds
 * two labels runs their words together into one the page's list does not declare
 * (`issue-page/page-words.ts`'s `DECLARED_WORDS`).
 */
export function ThreadHead({
  controlHeight,
  count,
  onOrderChange,
  order,
}: {
  /** The order control's height, added to the design language's ghost control's: none, as every
   *  surface draws it, unless the host draws its controls at another height, as Threads draws
   *  them by the pointer (dispatch://INFRA-6935, content U8). */
  controlHeight?: string;
  count: number;
  /** Turns the reader's order over; none where the host draws no control (a thread whose host
   *  keeps the one order). */
  onOrderChange: ((order: ThreadOrder) => void) | undefined;
  order: ThreadOrder;
}): ReactNode {
  const page = usePageWords();
  if (onOrderChange === undefined || count === 0) {
    return null;
  }
  return (
    <div className="flex flex-wrap items-center gap-2" data-thread-head="">
      <span className={`text-xs font-semibold ${pageQuietText}`} {...page?.pageChrome}>
        {/* The count is a value, so it carries the page's other mark: a number inside the page's
            own words is a word its list cannot declare (R21). */}
        <span {...page?.authorText}>{count}</span>
        {` ${repliesWord(count)}`}
      </span>
      {count < 2 ? null : (
        <button
          aria-label={`Thread order: ${THREAD_ORDER_LABELS[order]}`}
          className={`${dsGhostControl} ${pageQuietText}${controlHeight === undefined ? "" : ` ${controlHeight}`}`}
          data-thread-order={order}
          onClick={() => onOrderChange(order === "oldest" ? "newest" : "oldest")}
          type="button"
          {...page?.pageChrome}
        >
          <OrderIcon />
          {THREAD_ORDER_LABELS[order]}
        </button>
      )}
    </div>
  );
}
