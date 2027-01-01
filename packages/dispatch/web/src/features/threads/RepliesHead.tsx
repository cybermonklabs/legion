import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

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
        <span className="flex h-7 items-center pointer-coarse:h-9">
          <Button
            aria-label={`Thread order: ${THREAD_ORDER_LABELS[order]}`}
            data-thread-order={order}
            icon="order"
            onClick={() => onOrderChange(order === "oldest" ? "newest" : "oldest")}
            variant="plain"
          >
            {THREAD_ORDER_LABELS[order]}
          </Button>
        </span>
      )}
    </div>
  );
}
