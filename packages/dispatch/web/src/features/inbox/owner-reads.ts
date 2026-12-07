import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { projectsQuery } from "../../api/queries";
import type { Ask } from "../../api/types";
import { askArtifactId } from "./ask-comment";

/**
 * The reads that carry an ask besides its own thread and the Inbox: the lists of whatever owns it
 * - its issue, or the project document it is written on. The Inbox's rows are its view's, which
 * Dispatch reads again after the write (`inbox-query.ts`).
 */
export function ownerListKeys(ask: Ask): QueryKey[] {
  if (ask.issue_key === null) {
    return [["artifact", askArtifactId(ask)], projectsQuery().queryKey];
  }
  return [["asks", ask.issue_key], ["issue", ask.issue_key], ["issues"]];
}

/**
 * An answer, clarification or hand-on can change whose turn it is. Refresh the owner's reads so
 * the issue page, document margin and ask block show the same turn.
 */
export function invalidateOwnerReads(queryClient: QueryClient, ask: Ask): void {
  for (const queryKey of ownerListKeys(ask)) {
    void queryClient.invalidateQueries({ queryKey });
  }
}
