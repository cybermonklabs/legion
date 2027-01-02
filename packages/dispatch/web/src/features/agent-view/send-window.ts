import type { Message } from "@legion/contracts";
import { DELIVERY_ACCEPT_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";

export function acceptWindowEnd(
  source: Pick<Message, "created_at" | "deliveries">
): number | undefined {
  const opened = [source.created_at, ...(source.deliveries ?? []).map((tried) => tried.created_at)]
    .map(Date.parse)
    .filter(Number.isFinite);
  return opened.length === 0 ? undefined : Math.max(...opened) + DELIVERY_ACCEPT_WINDOW_MS;
}
