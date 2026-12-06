import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { inboxQuery, projectsQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { Ask } from "../../api/types";
import { askArtifactId } from "./ask-comment";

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

/** Puts `landed`, the ask as Dispatch answered a write of it, in place of its row in its owner's
 *  ask list - its issue's, or that of the project document it is written on, which the margin
 *  reads its open asks from (`useAnsweredAsks`) - over any read of that list still out
 *  (`replaceQueryData`). A row keeps the fields only the list carries, such as an issue's
 *  `last_reply`. */
export function writeOwnerAsk(queryClient: QueryClient, landed: Ask): void {
  const list =
    landed.issue_key === null
      ? ["artifact", askArtifactId(landed), "asks"]
      : ["asks", landed.issue_key];
  replaceQueryData<readonly Ask[]>(queryClient, list, (rows) =>
    rows?.map((row) => (row.id === landed.id ? { ...row, ...landed } : row))
  );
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
