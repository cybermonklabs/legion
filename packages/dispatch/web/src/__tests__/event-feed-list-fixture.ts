import type { QueryFunctionContext } from "@tanstack/react-query";

import { createApiClient, type WriteOnlyApiClient } from "../api/client";
import { readerOf } from "../api/read-purpose";

export interface DeferredListQuery {
  api: WriteOnlyApiClient;
  key: readonly unknown[];
  queryFn: (context: QueryFunctionContext) => Promise<string>;
  release: (load: number) => void;
  releaseAll: () => void;
  starts: () => number;
}

/**
 * A list query whose every load is released by the test, so a scenario can say exactly which
 * load is in flight when an event arrives. Each load is the page's own request: a
 * `DispatchQueryClient` made with this `api` binds the query function's reader (`readerOf`),
 * and `api`'s transport holds the response. So a load is out from the moment it is handed to
 * transport, from where its answer may be composed (`ReadOwner.composing`). `starts` counts
 * loads; `release(n)` answers load n with a list whose one row is titled `list-n`.
 */
export function deferredListQuery(): DeferredListQuery {
  const pending = new Map<number, (response: Response) => void>();
  let starts = 0;
  const answer = (load: number) => Response.json([{ key: "CORE-1", title: `list-${load}` }]);
  return {
    api: createApiClient(() => {
      const { promise, resolve } = Promise.withResolvers<Response>();
      pending.set(++starts, resolve);
      return promise;
    }),
    key: ["issues", "project", "CORE"],
    queryFn: async (context) => {
      const [row] = await readerOf(context).listIssues({ project: "CORE" });
      return row.title;
    },
    release: (load: number) => pending.get(load)?.(answer(load)),
    // No load may outlive its test: a promise still pending at teardown keeps the runner's
    // event loop holding a query function from a torn-down render.
    releaseAll: () => {
      for (const [load, resolve] of pending) {
        resolve(answer(load));
      }
      pending.clear();
    },
    starts: () => starts,
  };
}
