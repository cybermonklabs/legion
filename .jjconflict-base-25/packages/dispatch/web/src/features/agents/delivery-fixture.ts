import type { MessageDelivery } from "../../api/types";

export function messageDeliveryFields(): Pick<
  MessageDelivery,
  "accepted_as" | "accepted_at" | "duplicate" | "requested_by"
> {
  return {
    accepted_as: null,
    accepted_at: null,
    duplicate: false,
    requested_by: null,
  };
}
