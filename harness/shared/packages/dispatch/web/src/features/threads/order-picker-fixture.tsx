import type { ReactNode } from "react";

import { THREAD_ORDER_LABELS, useThreadOrder } from "./thread-order";

export function OrderPicker(): ReactNode {
  const [order, setOrder] = useThreadOrder();
  const other = order === "oldest" ? "newest" : "oldest";
  return (
    <button onClick={() => setOrder(other)} type="button">
      {THREAD_ORDER_LABELS[other]}
    </button>
  );
}
