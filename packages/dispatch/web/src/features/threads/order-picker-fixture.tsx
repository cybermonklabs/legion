import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { THREAD_ORDER_LABELS, useThreadOrder } from "./thread-order";

export function OrderPicker(): ReactNode {
  const [order, setOrder] = useThreadOrder();
  const other = order === "oldest" ? "newest" : "oldest";
  return <Button onClick={() => setOrder(other)}>{THREAD_ORDER_LABELS[other]}</Button>;
}
