import type { Ask } from "../../api/types";

/** Fixed option labels on the wire, matched by api/reviews.go's reviewFromAnswer and offered by
 *  docs/approval_review.go's ApprovalOptionApprove and ApprovalOptionRequestChanges. */
export const APPROVE = "Approve";
export const REQUEST_CHANGES = "Request changes";

/** An approval request's own persisted result, not its document's latest review. A later review
 *  can change that document without changing this answer. Unknown or malformed choices never
 *  count as approval; the server accepts exactly one of these two fixed choices. */
export function approvalAnswer(
  ask: Pick<Ask, "answer" | "kind" | "state">
): "approved" | "changes_requested" | undefined {
  if (ask.kind !== "approval" || ask.state !== "answered") return undefined;
  const selected = ask.answer?.selected;
  if (selected?.length !== 1) return undefined;
  switch (selected[0]) {
    case APPROVE:
      return "approved";
    case REQUEST_CHANGES:
      return "changes_requested";
    default:
      return undefined;
  }
}
