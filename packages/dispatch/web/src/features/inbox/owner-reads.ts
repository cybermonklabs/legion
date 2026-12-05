import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { meInboxKey, openAsksKey, projectsQuery } from "../../api/queries";
import type { Ask } from "../../api/types";
import { askArtifactId } from "./ask-comment";

/**
 * The reads that carry an ask besides its own thread: the Inbox's - the open asks, and the one
 * read the page draws the reader's own asks from (`one-read-cache.ts`) - and the lists of whatever
 * owns it - its issue, or the project document it is written on.
 */
export function ownerReadKeys(ask: Ask): QueryKey[] {
  const keys: QueryKey[] = [openAsksKey, meInboxKey];
  if (ask.issue_key === null) {
    keys.push(["artifact", askArtifactId(ask)], projectsQuery().queryKey);
  } else {
    keys.push(["asks", ask.issue_key], ["issue", ask.issue_key], ["issues"]);
  }
  return keys;
}

/**
 * An answer, clarification or hand-on can change whose turn it is. Refresh the Inbox's reads and
 * the owner's reads so the issue page, document margin and ask block show the same turn.
 */
export function invalidateOwnerReads(queryClient: QueryClient, ask: Ask): void {
  for (const queryKey of ownerReadKeys(ask)) {
    void queryClient.invalidateQueries({ queryKey });
  }
}
