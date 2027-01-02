import type { ArtifactV2, IssueListItemV2 } from "@legion/contracts/dispatch-api-v2";

import { artifactAtAddress } from "./issue-cache";

export type LinkedIssue = Pick<IssueListItemV2, "key" | "primary_artifact_id" | "status" | "title">;

export type LinkedDocument = Pick<
  ArtifactV2,
  "id" | "kind" | "latest_version" | "name" | "primary" | "slug"
>;

export function linkedIssue({ key, primary_artifact_id, status, title }: LinkedIssue): LinkedIssue {
  return { key, primary_artifact_id, status, title };
}

export function linkedDocument(
  rows: readonly ArtifactV2[],
  address: string
): LinkedDocument | null {
  const standing = rows.filter(({ retired }) => retired !== true);
  const named = artifactAtAddress(standing, address);
  if (named === undefined) return null;
  const { id, kind, latest_version, name, primary, slug } = named;
  return { id, kind, latest_version, name, primary, slug };
}
