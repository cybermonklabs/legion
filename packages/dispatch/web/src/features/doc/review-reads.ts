import type { QueryKey } from "@tanstack/react-query";

import { meInboxKey, openAsksKey } from "../../api/queries";
import type { Artifact } from "../../api/types";

type ReviewDocument = Pick<Artifact, "id" | "issue_key" | "project"> & { readonly slug?: string };

/** The reads that a stored review of `document` makes stale: its own reads, the open asks, the
 *  one read, which the Inbox draws the reader's own approval asks from, and its owner's, an
 *  issue's documents and asks or a project's document list and reference card. */
export function reviewReadKeys(document: ReviewDocument): readonly QueryKey[] {
  const { id, issue_key, project, slug } = document;
  const keys: QueryKey[] = [["artifact-reviews", id], ["artifact", id], openAsksKey, meInboxKey];
  if (issue_key !== null) {
    keys.push(["issue", issue_key], ["artifacts", issue_key], ["asks", issue_key]);
  } else {
    keys.push(["project", project, "artifacts"]);
    if (slug !== undefined) keys.push(["artifact-ref", `${project}/${slug}`]);
  }
  return keys;
}
