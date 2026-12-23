import type { MessageDelivery } from "../../api/types";

export function messageDeliveryFields(): Pick<
  MessageDelivery,
  "accepted_as" | "accepted_at" | "duplicate" | "requested_by" | "held_reason" | "held_at"
> {
  return {
    accepted_as: null,
    accepted_at: null,
    duplicate: false,
    held_reason: null,
    held_at: null,
    requested_by: null,
  };
}
