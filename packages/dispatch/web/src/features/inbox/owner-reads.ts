import { hashKey, type QueryClient, type QueryKey } from "@tanstack/react-query";

import { inboxQuery, projectsQuery } from "../../api/queries";
import type { Artifact, Ask } from "../../api/types";
import { approvalDocuments } from "../doc/form-refusals";
import { reviewReadKeys } from "../doc/review-reads";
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
 * owner's reads so the issue page, document margin and ask block show the same turn.
 */
export function invalidateOwnerReads(queryClient: QueryClient, ask: Ask): void {
  for (const queryKey of ownerReadKeys(ask)) {
    void queryClient.invalidateQueries({ queryKey });
  }
}

/**
 * An answer to an approval request stores a review of every document the request names, so the
 * reads those reviews make stale go with the owner's: each document's own reads, its issue's or
 * its project's lists and reference card (`doc/review-reads.ts`), and the owner's above, each
 * key read again once. A document the cache has not read keeps its own two reads alone, since
 * its owner is not known here. An answer to anything else names no document and refreshes the
 * owner's reads alone.
 */
export function invalidateAnsweredAskReads(queryClient: QueryClient, ask: Ask): void {
  const keys: QueryKey[] = [...ownerReadKeys(ask)];
  for (const { artifact_id: id } of approvalDocuments(ask.approval)) {
    const read = queryClient.getQueryData<Artifact>(["artifact", id]);
    if (read === undefined) {
      keys.push(["artifact", id], ["artifact-reviews", id]);
    } else {
      keys.push(...reviewReadKeys(read));
    }
  }
  const seen = new Set<string>();
  for (const queryKey of keys) {
    const key = hashKey(queryKey);
    if (seen.has(key)) continue;
    seen.add(key);
    void queryClient.invalidateQueries({ queryKey });
  }
}
