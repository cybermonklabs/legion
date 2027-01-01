import { queryOptions } from "@tanstack/react-query";

import type { RefreshTarget } from "../../../api/query-refresh";
import type { DispatchEvent } from "../../../api/types";
import { type ChangeRun, readChangeRun, reopenDelay, runGone } from "./run-api";

export const RUN_READS = "going-run";

export const CONVERSATION_READS = "going-conversations";

function undoLeft(data: unknown): data is ChangeRun {
  return (data as ChangeRun | undefined)?.undoable === true;
}

export function runQuery(id: string) {
  return queryOptions({
    gcTime: 0,
    queryFn: ({ signal }) => readChangeRun(id, signal),
    queryKey: [RUN_READS, id],
    refetchOnMount: (query) => (undoLeft(query.state.data) ? "always" : true),
    retry: (_count, error) => !runGone(error),
    retryDelay: reopenDelay,
  });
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
