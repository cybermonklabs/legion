import type { ArtifactV2, PageOfArtifactV2 } from "@legion/contracts/dispatch-api-v2";

import { api } from "./client";
import { LARGEST_PAGE, wholeList } from "./whole-list";

const wholeArtifactList = wholeList<PageOfArtifactV2, ArtifactV2>({
  keyOf: ({ id }) => id,
  limit: LARGEST_PAGE,
  rowsJoinAtEnd: true,
  rowsOf: ({ items }) => items,
});

/** Every document and file that the issue holds, oldest first. */
export async function issueArtifacts(issue: string): Promise<ArtifactV2[]> {
  const { rows } = await wholeArtifactList((page) => api.listArtifacts({ issue }, page));
  return rows;
}
