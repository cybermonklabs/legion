import type { Receipt } from "./contract";

/**
 * The receipt source for the issue snapshots of the read model. Only a snapshot gives an issue's
 * title, state and ancestors, so this receipt also covers the ancestry links that scope a count to
 * an issue tree.
 */
export const issueSnapshotsSource = "issue snapshots";

export const unverifiedIssueSnapshotsReason =
  "Activity could not verify issue snapshots for this selection.";

/**
 * Why an issue count of this selection is not proved complete, or undefined when it is. Only a
 * complete issue-snapshot receipt proves a count: a receipt that is absent proves nothing, and a
 * receipt that is not complete gives its own reason. Experiments have no issue records.
 */
export function issueCoverageGap({
  scope,
  coverage,
}: Pick<Receipt, "scope" | "coverage">): string | undefined {
  if (scope.kind === "experiments") return undefined;
  const receipts = coverage.filter(
    ({ source, host }) => source === issueSnapshotsSource && host === null
  );
  const gap = receipts.find(({ state }) => state !== "complete");
  if (gap) return gap.detail?.trim() || unverifiedIssueSnapshotsReason;
  return receipts.length === 0 ? unverifiedIssueSnapshotsReason : undefined;
}
