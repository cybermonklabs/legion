import type { ArtifactsV2, ArtifactV2 } from "@legion/contracts/dispatch-api-v2";

import { api } from "./client";
import { sameRead } from "./read-purpose";

const LARGEST_PAGE = 200;

/** The place of the page after this one, which the list answers inside that page's address. */
export function nextPlace({ next }: Pick<ArtifactsV2, "next">): string | undefined {
  if (next === null) return undefined;
  return new URLSearchParams(next.slice(next.indexOf("?"))).get("page_token") ?? undefined;
}

/** Every row that the filters keep, oldest first. */
export async function allArtifacts(
  filters: Omit<Parameters<typeof api.listArtifacts>[0], "limit" | "page_token">
): Promise<ArtifactV2[]> {
  const same = sameRead();
  const rows: ArtifactV2[] = [];
  let place: string | undefined;
  do {
    const page = await same(() =>
      api.listArtifacts({ ...filters, limit: LARGEST_PAGE, page_token: place })
    );
    rows.push(...(page.items ?? []));
    place = nextPlace(page);
  } while (place !== undefined);
  return rows;
}
