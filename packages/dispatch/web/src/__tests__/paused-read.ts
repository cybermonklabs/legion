import { expect } from "bun:test";
import { focusManager, type QueryClient, type QueryKey } from "@tanstack/react-query";
import { act, waitFor } from "@testing-library/react";

import { NetworkError } from "../api/client";

/**
 * Reads `queryKey` in a hidden tab with a first attempt that fails, so the read waits to retry until
 * `resumeReads`. Reads of other keys still run, as they do in a hidden tab: a page taken offline
 * would pause those too, and a write that also reads one of them would wait for it.
 */
export async function pauseRead(client: QueryClient, queryKey: QueryKey): Promise<void> {
  const query = client.getQueryCache().find({ exact: true, queryKey });
  if (query === undefined) throw new Error(`no query is drawn for ${JSON.stringify(queryKey)}`);
  const own = query.options;
  const { queryFn } = own;
  if (typeof queryFn !== "function") throw new Error("the query has no function to retry");
  let attempts = 0;
  act(() => focusManager.setFocused(false));
  act(() => {
    void query
      .fetch({
        ...own,
        queryFn: (context) => {
          attempts += 1;
          if (attempts === 1) throw new NetworkError("/", new Error("the first attempt failed"));
          return queryFn(context);
        },
        retry: 1,
        retryDelay: 0,
      })
      .catch(() => undefined);
  });
  await waitFor(() => expect(query.state.fetchStatus).toBe("paused"));
  query.setOptions(own);
}

export function resumeReads(): void {
  act(() => focusManager.setFocused(undefined));
}
