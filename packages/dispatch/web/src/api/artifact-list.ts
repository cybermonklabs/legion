import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";

import { type ArtifactOwner, api } from "./client";
import { sameRead } from "./read-purpose";

const LARGEST_PAGE = 200;

/** Every document and file that the owner holds, oldest first. */
export async function allArtifacts(owner: ArtifactOwner): Promise<ArtifactV2[]> {
  const same = sameRead();
  const first = await api.listArtifacts(owner, { limit: LARGEST_PAGE });
  const rows = [...first.items];
  for (let { next } = first; next !== null; ) {
    const address = next;
    const page = await same(() => api.nextArtifacts(address));
    rows.push(...page.items);
    next = page.next;
  }
  return rows;
}
