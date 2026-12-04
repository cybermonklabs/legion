import type { ReactNode } from "react";

import { THREAD_ORDER_LABELS, useThreadOrder } from "./thread-order";

/** The other thread order, picked through the one preference every thread reads, as the Inbox's
 *  View menu (`DisplayMenu`) picks it. */
export function OrderPicker(): ReactNode {
  const [order, setOrder] = useThreadOrder();
  const other = order === "oldest" ? "newest" : "oldest";
  return (
    <button onClick={() => setOrder(other)} type="button">
      {THREAD_ORDER_LABELS[other]}
    </button>
  );
}
