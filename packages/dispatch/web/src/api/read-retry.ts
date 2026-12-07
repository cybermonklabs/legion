import { type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";

import { INTERACTIVE_READ, personWaitsOn, promoteFetchOut, readingAs } from "./read-purpose";

/** The Retry of a query read, with the failure it last saw.
 *  An automatic fetch clears a failed first read's error before it has answered.
 *  Keep that error until an answer arrives or the query changes.
 *  Retry promotes the fetch it joins so the person's read waits for no background start.
 *  It names its own read interactive without relying on a window gesture watcher.
 *  Only a fetch a person waits on makes Retry busy. */
export function useReadRetry<Answer, TError>(
  read: {
    readonly data: unknown;
    readonly error: TError | null;
    readonly isFetching: boolean;
    readonly refetch: (options: { cancelRefetch: boolean }) => Promise<Answer>;
  },
  queryKey: QueryKey
): {
  readonly error: TError | null;
  readonly retry: () => Promise<Answer>;
  readonly retrying: boolean;
} {
  const client = useQueryClient();
  const query = client.getQueryCache().find({ exact: true, queryKey });
  const last = useRef({ query, error: read.error });
  if (last.current.query !== query || read.data !== undefined || read.error !== null) {
    last.current = { query, error: read.error };
  }
  const [, redraw] = useState(0);
  return {
    error: last.current.error,
    retry: () => {
      const out = client.getQueryCache().find({ exact: true, queryKey });
      if (out !== undefined) promoteFetchOut(client, out);
      // Promotion changes no query state, so the press redraws its busy state itself.
      redraw((press) => press + 1);
      return readingAs(client, INTERACTIVE_READ, () => read.refetch({ cancelRefetch: false }));
    },
    retrying: read.isFetching && query !== undefined && personWaitsOn(client, query),
  };
}
