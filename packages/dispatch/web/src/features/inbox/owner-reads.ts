import type { Ask } from "@legion/contracts";
import type { QueryClient, QueryKey } from "@tanstack/react-query";
import { inboxKey, projectsQuery } from "../../api/queries";
import { nameRow } from "../../api/query-refresh";
import { askArtifactId } from "./ask-comment";

export function ownerListKeys(ask: Ask): QueryKey[] {
  if (ask.issue_key === null) {
    return [["artifact", askArtifactId(ask)], projectsQuery().queryKey];
  }
  return [["asks", ask.issue_key], ["issue", ask.issue_key], ["issues"]];
}

export function ownerReadKeys(ask: Ask): QueryKey[] {
  return [inboxKey, ...ownerListKeys(ask)];
}

export function nameAskRow(queryClient: QueryClient, ask: Ask): void {
  if (ask.issue_key !== null) nameRow(queryClient, ["asks", ask.issue_key], ask.id);
}

export function invalidateOwnerReads(queryClient: QueryClient, ask: Ask): Promise<unknown> {
  nameAskRow(queryClient, ask);
  return Promise.all(
    ownerReadKeys(ask).map((queryKey) => queryClient.invalidateQueries({ queryKey }))
  );
}
