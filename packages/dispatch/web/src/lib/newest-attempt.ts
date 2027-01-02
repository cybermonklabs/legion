import type { Message, MessageDelivery } from "@legion/contracts";

import { compareTimestamps } from "./timestamps";

export function newestAttempt(
  items: readonly Pick<Message, "deliveries">[]
): MessageDelivery | undefined {
  let last: MessageDelivery | undefined;
  for (const attempt of items.flatMap((item) => item.deliveries ?? [])) {
    if (last === undefined || compareTimestamps(attempt.created_at, last.created_at) >= 0) {
      last = attempt;
    }
  }
  return last;
}
