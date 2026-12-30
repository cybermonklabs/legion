import type { QueryKey } from "@tanstack/react-query";

import { artifactReviewsQuery, inboxQuery } from "../../api/queries";
import type { Artifact } from "../../api/types";

type ReviewDocument = Pick<Artifact, "id" | "issue_key" | "project"> & { readonly slug?: string };

export function reviewReadKeys(document: ReviewDocument): readonly QueryKey[] {
  const { id, issue_key, project, slug } = document;
  const keys: QueryKey[] = [
    artifactReviewsQuery(id).queryKey,
    ["artifact", id],
    inboxQuery().queryKey,
  ];
  if (issue_key !== null) {
    keys.push(["issue", issue_key], ["artifacts", issue_key], ["asks", issue_key]);
  } else {
    keys.push(["project", project, "artifacts"]);
    if (slug !== undefined) keys.push(["artifact-ref", `${project}/${slug}`]);
  }
  return keys;
}
