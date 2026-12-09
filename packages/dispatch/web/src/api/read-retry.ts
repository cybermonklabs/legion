import { hashKey, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useMemo, useRef, useState } from "react";

import {
  INTERACTIVE_READ,
  openInteractiveScope,
  personWaitsOn,
  promoteFetchOutOf,
  readingAs,
} from "./read-purpose";

/** What a read's Retry calls to read it again: its observer's `refetch`. */
type Refetch<Answer> = (options: { cancelRefetch: boolean }) => Promise<Answer>;

/** The Retries of the reads a caller draws together (`useReadRetries`). */
export interface ReadRetries {
  /** Reads the query under `queryKey` again as the person's read, through `refetch`. */
  readonly retry: <Answer>(queryKey: QueryKey, refetch: Refetch<Answer>) => Promise<Answer>;
  /** Whether the Retry of the query under `queryKey` is busy, given its `isFetching`. */
  readonly retrying: (queryKey: QueryKey, isFetching: boolean) => boolean;
}

/** The Retries of reads a caller draws in one list, whose number can change (`useQueries`).
 *  A press opens its interactive scope and promotes the fetch out of its key so the person's
 *  read waits for no background start. It joins that fetch rather than cancelling it, and names
 *  its read interactive itself. The fetch holds the scope through its answer and dependent mounts.
 *  Promotion changes no query state, so a press redraws its caller itself.
 *  Only a fetch a person waits on makes a Retry busy. */
export function useReadRetries(): ReadRetries {
  const client = useQueryClient();
  const [, redraw] = useState(0);
  return useMemo(
    (): ReadRetries => ({
      retry: (queryKey, refetch) => {
        openInteractiveScope(client);
        promoteFetchOutOf(client, queryKey);
        redraw((press) => press + 1);
        return readingAs(client, INTERACTIVE_READ, () => refetch({ cancelRefetch: false }));
      },
      retrying: (queryKey, isFetching) => {
        if (!isFetching) return false;
        const query = client.getQueryCache().get(hashKey(queryKey));
        return query !== undefined && personWaitsOn(client, query);
      },
    }),
    [client]
  );
}

/** The failure a query read last saw.
 *  An automatic fetch clears a failed first read's error before it has answered.
 *  Keep that error until an answer arrives or the query changes. */
export function useKeptReadError<TError>(
  read: { readonly data: unknown; readonly error: TError | null },
  queryKey: QueryKey
): TError | null {
  const client = useQueryClient();
  const query = client.getQueryCache().get(hashKey(queryKey));
  const last = useRef({ query, error: read.error });
  if (last.current.query !== query || read.data !== undefined || read.error !== null) {
    last.current = { query, error: read.error };
  }
  return last.current.error;
}

/** The Retry of a query read, with the failure it last saw (`useKeptReadError`).
 *  Retry promotes the fetch it joins so the person's read waits for no background start.
 *  It opens its scope and names its own read interactive without a window gesture watcher.
 *  Only a fetch a person waits on makes Retry busy (`useReadRetries`).
 *  `retrying` reads the query's `isFetching` only when the caller reads it. TanStack draws a
 *  component again for a field only once a render has read it, so a page that draws no busy Retry
 *  is not drawn again as each fetch starts and ends. */
export function useReadRetry<Answer, TError>(
  read: {
    readonly data: unknown;
    readonly error: TError | null;
    readonly isFetching: boolean;
    readonly refetch: Refetch<Answer>;
  },
  queryKey: QueryKey
): {
  readonly error: TError | null;
  readonly retry: () => Promise<Answer>;
  readonly retrying: boolean;
} {
  const retries = useReadRetries();
  const error = useKeptReadError(read, queryKey);
  return {
    error,
    retry: () => retries.retry(queryKey, read.refetch),
    get retrying() {
      return retries.retrying(queryKey, read.isFetching);
    },
  };
}
