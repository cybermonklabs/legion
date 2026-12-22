import { lazy } from "react";
import type { IssuesTable } from "../project/IssuesTable";
import { importWhenOnline } from "../shell/DeploymentResilience";

let loading: Promise<{ default: typeof IssuesTable }> | undefined;

function loadIssuesTable() {
  loading ??= importWhenOnline(() => import("../project/IssuesTable")).then((module) => ({
    default: module.IssuesTable,
  }));
  return loading;
}

export const PriorityIssuesTable = lazy(loadIssuesTable);

/** Starts the selected fault tab's table while the priorities read is still out. */
export function preloadPriorityIssuesTable(): void {
  // Leave rejection on the shared promise for React to report at the page's error boundary.
  void loadIssuesTable().catch(() => undefined);
}
