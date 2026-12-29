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

export function preloadPriorityIssuesTable(): void {
  void loadIssuesTable().catch(() => undefined);
}
