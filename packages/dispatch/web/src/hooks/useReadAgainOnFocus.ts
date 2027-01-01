import { hashKey, type QueryKey, type QueryState, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { readOut } from "../api/query-client";
import { backgroundRead, readingAs } from "../api/read-purpose";

const errored = (state: QueryState): boolean => state.status === "error";

export function useReadAgainOnFocus({
  failed = false,
  failedRead = errored,
  queryKey,
  watches,
}: {
  readonly failed?: boolean;
  readonly failedRead?: (state: QueryState) => boolean;
  readonly queryKey: QueryKey;
  readonly watches: boolean;
}): void {
  const queryClient = useQueryClient();
  const queryHash = hashKey(queryKey);
  const shown = useRef({ failed, failedRead });
  shown.current = { failed, failedRead };
  useEffect(() => {
    if (!watches) return;
    let stopped = false;
    let awaited: Promise<unknown> | undefined;
    const onFocus = () => {
      const query = queryClient.getQueryCache().get(queryHash);
      if (query === undefined) return;
      const { queryKey } = query;
      const readAgain = () =>
        void readingAs(backgroundRead(), () =>
          queryClient.refetchQueries({ exact: true, queryKey }, { cancelRefetch: false })
        );
      const out = readOut(queryClient, queryKey);
      if (out === undefined) {
        if (shown.current.failed || shown.current.failedRead(query.state)) readAgain();
        return;
      }
      if (out === awaited) return;
      awaited = out;
      const settled = () => {
        if (!stopped && shown.current.failedRead(query.state)) readAgain();
      };
      void out.then(settled, settled);
    };
    window.addEventListener("focus", onFocus);
    return () => {
      stopped = true;
      window.removeEventListener("focus", onFocus);
    };
  }, [queryClient, queryHash, watches]);
}
