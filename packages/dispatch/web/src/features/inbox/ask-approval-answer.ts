import type { Ask } from "../../api/types";

/** The exact choices accepted for an approval request by Dispatch. */
export const APPROVE = "Approve";
export const REQUEST_CHANGES = "Request changes";

/** The answer to this request, not the document's latest review. */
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
