import { expect, test } from "bun:test";
import type { QueryOptions, QueryParams, Store } from "../store";
import { StoreReadError } from "../store";
import { readPulls, statusSinceRoute } from "./status-since";

function overflow(queryName: string): Store {
  return {
    async query<Row>(name: string, _sql: string, _params?: QueryParams, options?: QueryOptions) {
      if (name !== queryName) return [];
      if ((options?.limit ?? 0) < 2001) throw new StoreReadError("Store exceeded its row limit.");
      return Array.from({ length: 2001 }, () => ({}) as Row);
    },
  };
}

test("a scope with too many credited pulls gets a smaller-scope error, not a store outage", async () => {
  await expect(
    readPulls(overflow("status-since/pulls"), ["DEMO-1"], Date.now(), new AbortController().signal)
  ).rejects.toMatchObject({ status: 422 });
});

test("too many changes get a shorter-window error, not a store outage", async () => {
  const url = new URL("http://localhost/api/status-since?root=DEMO-1");
  const context = {
    request: new Request(url),
    url,
    store: overflow("status-since/dispatch"),
    tree: async () => ({ root: "DEMO-1", relatedRoots: [], nodes: [] }),
  };
  await expect(Promise.resolve(statusSinceRoute.handle(context))).rejects.toMatchObject({
    status: 422,
  });
});
