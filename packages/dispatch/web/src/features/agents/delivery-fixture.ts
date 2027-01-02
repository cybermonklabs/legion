import type { MessageDelivery } from "@legion/contracts";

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

export function momentOnPage(at: string): string {
  return new Date(at).toLocaleString(undefined, { dateStyle: "short", timeStyle: "short" });
}
