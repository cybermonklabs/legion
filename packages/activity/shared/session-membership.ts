import { type Receipt, sessionsBeingAddedSource } from "./contract";

const issueMembershipSources = ["issue links", "memberships"];
const experimentMembershipSource = "experiment membership";

export const unverifiedSessionMembershipReason =
  "Activity could not verify which sessions belong to this selection.";

export function sessionMembershipGaps(receipt: Receipt) {
  const experiments = receipt.scope.kind === "experiments";
  return receipt.coverage.filter(
    ({ source, host, state }) =>
      state !== "complete" &&
      (experiments
        ? source === experimentMembershipSource ||
          (source === "legacy trial membership" && host !== null)
        : issueMembershipSources.includes(source))
  );
}

export function sessionMembershipGapReason(receipt: Receipt) {
  if (sessionMembershipGaps(receipt).length > 0) return unverifiedSessionMembershipReason;
  const pending = receipt.coverage.some(
    ({ source, state }) => source === sessionsBeingAddedSource && state !== "complete"
  );
  if (pending) return unverifiedSessionMembershipReason;
  const required =
    receipt.scope.kind === "experiments" ? [experimentMembershipSource] : issueMembershipSources;
  if (!required.every((source) => receipt.coverage.some((row) => row.source === source)))
    return unverifiedSessionMembershipReason;
}
