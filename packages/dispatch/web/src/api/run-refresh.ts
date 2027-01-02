import type { DispatchEvent } from "@legion/contracts";
import type { GoingRunWithPlan } from "@legion/contracts/dispatch-api-v2";
import type { RefreshTarget } from "./query-refresh";

export const RUN_READS = "going-run";

export function undoLeft(data: unknown): data is GoingRunWithPlan {
  return (data as GoingRunWithPlan | undefined)?.undoable === true;
}

function undoNames(data: unknown, issue: string): boolean {
  return (
    undoLeft(data) &&
    [
      ...(data.issues ?? []),
      ...(data.plan?.rows ?? []).flatMap((row) => [row.issue, row.created, row.item]),
    ].includes(issue)
  );
}

export function runRefreshTargets(event: DispatchEvent): RefreshTarget[] {
  if (event.type === "project.access_changed" || event.type === "access_group.changed") {
    return [{ queryKey: [RUN_READS] }];
  }
  const issue = event.issue_key;
  return issue === null ? [] : [{ queryKey: [RUN_READS], when: (data) => undoNames(data, issue) }];
}
