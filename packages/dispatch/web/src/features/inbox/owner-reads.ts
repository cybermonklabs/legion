import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { meInboxKey, openAsksKey, projectsQuery } from "../../api/queries";
import type { Ask } from "../../api/types";
import { askArtifactId } from "./ask-comment";

/** The lists of the issue or project document that owns the ask. */
export function ownerListKeys(ask: Ask): QueryKey[] {
  if (ask.issue_key === null) {
    return [["artifact", askArtifactId(ask)], projectsQuery().queryKey];
  }
  return [["asks", ask.issue_key], ["issue", ask.issue_key], ["issues"]];
}

/**
 * The reads that carry an ask besides its own thread: the Inbox's - the open asks, and the one
 * read the page draws the reader's own asks from (`one-read-cache.ts`) - and the lists of whatever
 * owns it - its issue, or the project document it is written on.
 */
export function ownerReadKeys(ask: Ask): QueryKey[] {
  return [openAsksKey, meInboxKey, ...ownerListKeys(ask)];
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
