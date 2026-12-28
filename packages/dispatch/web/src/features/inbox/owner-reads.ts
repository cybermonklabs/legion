import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { inboxQuery, projectsQuery } from "../../api/queries";
import type { Ask } from "../../api/types";
import { askArtifactId } from "./ask-comment";

export function ownerListKeys(ask: Ask): QueryKey[] {
  if (ask.issue_key === null) {
    return [["artifact", askArtifactId(ask)], projectsQuery().queryKey];
  }
  return [["asks", ask.issue_key], ["issue", ask.issue_key], ["issues"]];
}

export function ownerReadKeys(ask: Ask): QueryKey[] {
  return [inboxQuery().queryKey, ...ownerListKeys(ask)];
}

export function invalidateOwnerReads(queryClient: QueryClient, ask: Ask): Promise<unknown> {
  return Promise.all(
    ownerReadKeys(ask).map((queryKey) => queryClient.invalidateQueries({ queryKey }))
  );
}
