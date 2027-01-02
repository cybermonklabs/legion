import type { Ask } from "@legion/contracts";
import { hashKey, type QueryClient, type QueryKey } from "@tanstack/react-query";
import { inboxKey, projectsQuery } from "../../api/queries";
import type { Artifact } from "../../api/types";
import { approvalDocuments } from "../doc/approval-documents";
import { reviewReadKeys } from "../doc/review-reads";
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

export function invalidateOwnerReads(queryClient: QueryClient, ask: Ask): Promise<unknown> {
  return Promise.all(
    ownerReadKeys(ask).map((queryKey) => queryClient.invalidateQueries({ queryKey }))
  );
}

/** Reads the ask's owner again, and for an approval request every document it names, with the approval each document carries. */
export function invalidateRequestReviewReads(
  queryClient: QueryClient,
  ask: Ask,
  lead?: Artifact
): void {
  const keys = ownerReadKeys(ask);
  const owner = lead ?? { issue_key: ask.issue_key, project: ask.approval_artifact?.project ?? "" };
  for (const { artifact_id: id } of approvalDocuments(ask.approval)) {
    const document =
      queryClient.getQueryData<Artifact>(["artifact", id]) ??
      (id === lead?.id ? lead : { id, issue_key: owner.issue_key, project: owner.project });
    keys.push(...reviewReadKeys(document));
  }

  const seen = new Set<string>();
  for (const queryKey of keys) {
    const key = hashKey(queryKey);
    if (seen.has(key)) continue;
    seen.add(key);
    void queryClient.invalidateQueries({ queryKey });
  }
}
