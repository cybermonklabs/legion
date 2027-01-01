import type { DeliveryAttemptState } from "@legion/contracts";

export const DELIVERY_WORDS = {
  failed: "Not delivered",
  pending: "Sending",
  queued: "Queued",
  sent: "Sent",
} as const satisfies Record<DeliveryAttemptState, string>;
