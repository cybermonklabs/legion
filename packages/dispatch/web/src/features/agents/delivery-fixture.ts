import type { MessageDelivery } from "../../api/types";

export function messageDeliveryFields(): Pick<
  MessageDelivery,
  | "accepted_as"
  | "accepted_at"
  | "duplicate"
  | "error_session_id"
  | "requested_by"
  | "shown_as_comment"
> {
  return {
    accepted_as: null,
    accepted_at: null,
    duplicate: false,
    error_session_id: null,
    requested_by: null,
    shown_as_comment: false,
  };
}
