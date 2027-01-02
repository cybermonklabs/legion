import type { ArtifactV2, PageOfArtifactV2 } from "@legion/contracts/dispatch-api-v2";

import { type ArtifactOwner, api } from "./client";
import { wholeList } from "./whole-list";

const wholeArtifactList = wholeList<PageOfArtifactV2, ArtifactV2>({
  keyOf: ({ id }) => id,
  limit: 200,
  rowsJoinAtEnd: true,
  rowsOf: ({ items }) => items,
});

/** Every document and file that the owner holds, oldest first. */
export async function allArtifacts(owner: ArtifactOwner): Promise<ArtifactV2[]> {
  const { rows } = await wholeArtifactList((page) => api.listArtifacts(owner, page));
  return rows;
}
