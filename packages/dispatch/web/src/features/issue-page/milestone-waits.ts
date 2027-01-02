import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";

export interface MilestoneWaitLabel {
  readonly ref: string;
  readonly name: string;
  readonly issueKey: string | undefined;
}

export function openMilestoneWaitLabels(
  waits: Partial<MilestoneRead["waits_for"]> | undefined
): readonly MilestoneWaitLabel[] {
  const labels: MilestoneWaitLabel[] = [];
  for (const wait of waits?.milestone_details ?? []) {
    if (
      wait.missing ||
      wait.name === null ||
      wait.done_at !== null ||
      wait.issue_closed_at !== null ||
      wait.issue_status === "done"
    ) {
      continue;
    }
    labels.push({
      ref: wait.ref,
      name: wait.name,
      issueKey: wait.ref.includes("/") ? wait.issue_key : undefined,
    });
  }
  return labels;
}

export function hiddenWaitWords(kind: "issue" | "milestone", count: number): string {
  return `Needs ${count} ${kind}${count === 1 ? "" : "s"} not shown`;
}
