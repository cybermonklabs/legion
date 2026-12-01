import type { QueryKey } from "@tanstack/react-query";

import { inboxQuery } from "../../api/queries";
import type { Artifact } from "../../api/types";

type ReviewDocument = Pick<Artifact, "id" | "issue_key"> & {
  readonly project?: string | undefined;
  readonly slug?: string | undefined;
};

/** The reads that a stored review of `document` makes stale: its own reads, the Inbox, and its
 *  owner's, an issue's documents and asks or a project's document list and reference card. */
export function reviewReadKeys(document: ReviewDocument): readonly QueryKey[] {
  const { id, issue_key, project, slug } = document;
  const keys: QueryKey[] = [["artifact-reviews", id], ["artifact", id], inboxQuery().queryKey];
  if (issue_key !== null) {
    keys.push(["issue", issue_key], ["artifacts", issue_key], ["asks", issue_key]);
  } else if (project !== undefined) {
    keys.push(["project", project, "artifacts"]);
    if (slug !== undefined) keys.push(["artifact-ref", `${project}/${slug}`]);
  }
  return keys;
}
