import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";

import { api } from "./client";
import { sameRead } from "./read-purpose";
import { LARGEST_PAGE } from "./whole-list";

/** Every document and file that the issue holds, oldest first. */
export async function issueArtifacts(issue: string): Promise<ArtifactV2[]> {
  const same = sameRead();
  const first = await api.listArtifacts({ issue }, { limit: LARGEST_PAGE });
  const rows = [...first.items];
  for (let { next } = first; next !== null; ) {
    const address = next;
    const page = await same(() => api.nextArtifacts(address));
    rows.push(...page.items);
    next = page.next;
  }
  return rows;
}
