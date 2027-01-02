import { Icon } from "@legion/design/ui";
import type { ReactNode } from "react";

import { dsGhostControl } from "../../components/design-controls";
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
        // biome-ignore lint/plugin/native-control: the thread order toggle, the card's ghost control (dsGhostControl: 8 px inset, 28 px tall, 36 px on touch) with its icon beside the word; the design Button takes only a string child and no className
        <button
          aria-label={`Thread order: ${THREAD_ORDER_LABELS[order]}`}
          className={`${dsGhostControl} ${pageQuietText}`}
          data-thread-order={order}
          onClick={() => onOrderChange(order === "oldest" ? "newest" : "oldest")}
          type="button"
        >
          <Icon name="order" />
          {THREAD_ORDER_LABELS[order]}
        </button>
      )}
    </div>
  );
}
