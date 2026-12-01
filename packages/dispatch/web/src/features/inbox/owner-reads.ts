import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { inboxQuery, projectsQuery } from "../../api/queries";
import type { Ask } from "../../api/types";

/** A document ask's artifact; the server always sets it, so its absence is a contract error. */
export function askArtifactId(ask: Ask): string {
  if (ask.artifact_id === null || ask.artifact_id === undefined) {
    throw new Error("document ask is missing its artifact id");
  }
  return ask.artifact_id;
}

/**
 * The reads that carry an ask besides its own thread: the Inbox, and the lists of whatever owns
 * it - its issue, or the project document it is written on.
 */
export function ownerReadKeys(ask: Ask): QueryKey[] {
  const keys: QueryKey[] = [inboxQuery().queryKey];
  if (ask.issue_key === null) {
    keys.push(["artifact", askArtifactId(ask)], projectsQuery().queryKey);
  } else {
    keys.push(["asks", ask.issue_key], ["issue", ask.issue_key], ["issues"]);
  }
  return keys;
}

/**
 * An answer, clarification or hand-on can change whose turn it is. Refresh the Inbox and the
 * owner's reads so the issue page, document margin and ask block show the same turn.
 */
export function invalidateOwnerReads(queryClient: QueryClient, ask: Ask): void {
  for (const queryKey of ownerReadKeys(ask)) {
    void queryClient.invalidateQueries({ queryKey });
  }
}
