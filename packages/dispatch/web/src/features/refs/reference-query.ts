import {
  type QueryKey,
  type UseQueryOptions,
  type UseQueryResult,
  useQueries,
} from "@tanstack/react-query";
import { useContext } from "react";

import { ApiError } from "../../api/client";
import { ReferenceReadsHeld } from "./reference-reads-held";

/** The fields references draw from. Observer bookkeeping (mount flags and timestamps) is not
 * reference state and must not notify every reference when options are reconciled. */
type ReferenceAnswer<T> = Pick<
  UseQueryResult<T, Error>,
  "data" | "error" | "errorUpdateCount" | "status"
>;

/** A stable combiner lets QueriesObserver structurally share the consumed answer. */
function referenceAnswer(results: readonly UseQueryResult<unknown, Error>[]) {
  const result = results[0];
  return result === undefined
    ? undefined
    : {
        data: result.data,
        error: result.error,
        errorUpdateCount: result.errorUpdateCount,
        status: result.status,
      };
}

/** Whether a read failed because Dispatch answered that its record does not exist. */
export function answeredNotFound(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404;
}

/** Whether a read stands on anything but Dispatch's answer that its target does not exist: what
 *  a mount asks again (`REFERENCE_READ`). */
function notAnsweredMissing(query: { readonly state: { readonly error: unknown } }): boolean {
  return !answeredNotFound(query.state.error);
}

/**
 * What every read a drawn reference observes is held to when its read failed, which is two
 * cases. A target Dispatch answered
 * does not exist (a 404) is an answer: the reference is drawn as the words its writer wrote by
 * design (R8), and the read is not asked again because another reference to the same target
 * mounts, or the same one mounts again. TanStack's default asks such a read again on every
 * mount, each time with the tries `queryRetry` allows - by `retryOnMount` where the read holds
 * no data, and by `refetchOnMount` where it does, since a failed fetch marks the data it keeps
 * stale - so a page naming one missing target in several places asked for it over and over.
 * A failure that can pass - a 5xx, a dropped connection - is asked again when a reference to
 * that target next mounts, within the retry rule, so a target the page could not read a moment
 * ago comes to be named. A read that stands answered is held as it is: it is never stale by age
 * (`staleTime`), and only an event's invalidation makes it so. An invalidation still asks
 * either again, and so does a focus where the read asks for that (`refetchFailedOnFocus`, and
 * TanStack's default for every other read). It is an observer's option, never a query's: a page
 * of its own that observes the same key - an ask's, a document's - keeps TanStack's default.
 */
export const REFERENCE_READ = {
  refetchOnMount: notAnsweredMissing,
  retryOnMount: notAnsweredMissing,
} as const;

/**
 * One read a drawn reference makes, or none: `options` while the reference has what the read
 * needs, undefined until then. TanStack reads `retryOnMount` only where an observer subscribes
 * with its read enabled; an observer whose read is enabled later, or whose key changes - a
 * reference whose short id resolves after it mounts, a document whose id arrives with its
 * issue, a question map once a `#id` is typed - asks a failed read again whatever
 * `REFERENCE_READ` says (`shouldFetchOptionally`). So the read is a list of zero or one read
 * (`useQueries`): a read that arrives later is a new observer, which subscribes enabled and
 * holds to `REFERENCE_READ` as a read made at mount does. A read that says otherwise for itself
 * keeps what it says - the registry, which the shell's poller refreshes, is never read again on
 * mount. Under a hold (`ReferenceReadsHeld`) the observer stays unsubscribed, and subscribes when
 * the hold ends, under the same rule. Undefined while there is no read.
 */
export function useReferenceQuery<
  TQueryFnData,
  TData = TQueryFnData,
  TQueryKey extends QueryKey = QueryKey,
>(
  options: UseQueryOptions<TQueryFnData, Error, TData, TQueryKey> | undefined
): ReferenceAnswer<TData> | undefined {
  const held = useContext(ReferenceReadsHeld);
  const queries: UseQueryOptions<TQueryFnData, Error, TData, TQueryKey>[] =
    options === undefined ? [] : [{ ...REFERENCE_READ, ...options }];
  const answer = useQueries({ queries, combine: referenceAnswer, subscribed: !held });
  return answer as ReferenceAnswer<TData> | undefined;
}
