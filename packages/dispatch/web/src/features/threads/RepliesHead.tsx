import type { ReactNode } from "react";

import { dsGhostControl, OrderIcon } from "../../components/design-controls";
import { pageQuietText } from "../../theme/shell-classes";
import { THREAD_ORDER_LABELS, type ThreadOrder } from "./thread-order";

export function RepliesHead({
  count,
  onOrderChange,
  order,
}: {
  count: number;
  onOrderChange: (order: ThreadOrder) => void;
  order: ThreadOrder;
}): ReactNode {
  if (count === 0) return null;
  return (
    <div className="flex flex-wrap items-center gap-2" data-quote-skip="" data-thread-head="">
      <span className={`text-xs font-semibold ${pageQuietText}`}>
        {count} {count === 1 ? "reply" : "replies"}
      </span>
      {count < 2 ? null : (
        <button
          aria-label={`Thread order: ${THREAD_ORDER_LABELS[order]}`}
          className={`${dsGhostControl} ${pageQuietText}`}
          data-thread-order={order}
          onClick={() => onOrderChange(order === "oldest" ? "newest" : "oldest")}
          type="button"
        >
          <OrderIcon />
          {THREAD_ORDER_LABELS[order]}
        </button>
      )}
    </div>
  );
}
