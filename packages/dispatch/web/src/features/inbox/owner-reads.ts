import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { inboxQuery, projectsQuery } from "../../api/queries";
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
 * The reads that carry an ask besides its own thread: the Inbox, and the lists of whatever owns
 * it - its issue, or the project document it is written on.
 */
export function ownerReadKeys(ask: Ask): QueryKey[] {
  return [inboxQuery().queryKey, ...ownerListKeys(ask)];
}

/**
 * An answer, clarification or hand-on can change whose turn it is. Refresh the Inbox and the
 * owner's reads so the issue page, document margin and ask block show the same turn. The reads
 * are returned, so a press can stay held until they answer (`useAskHandOn`'s `holdThrough`).
 */
export function invalidateOwnerReads(queryClient: QueryClient, ask: Ask): Promise<unknown> {
  return Promise.all(
    ownerReadKeys(ask).map((queryKey) => queryClient.invalidateQueries({ queryKey }))
  );
}
