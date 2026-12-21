import type { SearchResult } from "@legion/contracts";
import type { APIRequestContext } from "@playwright/test";

import { expect } from "./test";

/** A successful write is not yet a searchable fixture. Wait for its exact hit, not any hit. */
export async function waitForKeywordHit(
  request: APIRequestContext,
  query: string,
  target: Pick<SearchResult, "id" | "kind">
): Promise<void> {
  await expect(async () => {
    const response = await request.get("/api/v1/search/results", {
      params: { keywords_only: true, q: query },
    });
    expect(response.status()).toBe(200);
    const body: { results: SearchResult[] } = await response.json();
    expect(body.results).toContainEqual(expect.objectContaining(target));
  }, `signed-in keyword search finds ${target.kind} ${target.id} for ${query}`).toPass({
    intervals: [100, 250, 500],
    timeout: 8000,
  });
}
