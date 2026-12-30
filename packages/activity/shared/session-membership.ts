import { type Receipt, sessionsBeingAddedSource } from "./contract";

const issueMembershipSources = ["issue links", "memberships"];
const experimentMembershipSource = "experiment membership";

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
  const gaps = sessionMembershipGaps(receipt);
  const pending = receipt.coverage.find(
    ({ source, state }) => source === sessionsBeingAddedSource && state !== "complete"
  );
  if (pending) gaps.push(pending);
  if (gaps.length > 0)
    return gaps
      .map(({ source, detail }) => detail || `Coverage for ${source} is incomplete.`)
      .join(" ");
  const required =
    receipt.scope.kind === "experiments" ? [experimentMembershipSource] : issueMembershipSources;
  if (!required.every((source) => receipt.coverage.some((row) => row.source === source)))
    return "This receipt does not establish session membership coverage.";
}
