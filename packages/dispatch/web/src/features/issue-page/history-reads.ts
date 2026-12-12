import {
  type InfiniteData,
  InfiniteQueryObserver,
  type InfiniteQueryObserverResult,
  infiniteQueryOptions,
  type NotifyOnChangeProps,
  notifyManager,
  type QueryClient,
  QueryObserver,
  type QueryObserverResult,
  replaceEqualDeep,
  useQueryClient,
} from "@tanstack/react-query";
import { useLayoutEffect, useMemo } from "react";

import { api } from "../../api/client";
import { type EventPages, mergeEventPages } from "../../api/event-feed";
import { handoffsQuery, issueStepsQuery } from "../../api/queries";
import type { DispatchEvent, HandoffSummary, IssueDetails, IssueSteps } from "../../api/types";
import { catchUpSteps } from "../steps/StepsTab";
import { historyLogKey, issueUnreadBoundaryQuery } from "./history-log";
import { HISTORY_EXCLUDED_TYPES } from "./history-model";

/** How many events a page of the log holds, as the server answers it. */
const PAGE = 200;

/** What the history draws from its opening's observers. */
export interface HistoryReads {
  readonly log: InfiniteQueryObserverResult<InfiniteData<DispatchEvent[]>, Error>;
  readonly runs: QueryObserverResult<IssueSteps, Error>;
  readonly handoffs: QueryObserverResult<HandoffSummary[], Error>;
  readonly unreadFrom: string | undefined;
}

/** The lifetime shared by a prepared opening, its busy place and its entries. */
export interface HistoryReadOwner {
  readonly getSnapshot: () => HistoryReads;
  readonly subscribe: (listener: () => void) => () => void;
  readonly update: (lastSeq: number, visitMark: number) => void;
  readonly setActive: (
    active: boolean,
    open: boolean,
    holdRead?: (read: Promise<unknown>, required?: boolean) => void
  ) => void;
}

/** The one option definition for the prepared owner and every later opening of it. */
function historyReadOptions(issueKey: string, lastSeq: number, visitMark: number) {
  return {
    log: infiniteQueryOptions({
      initialPageParam: null as number | null,
      queryKey: historyLogKey(issueKey),
      queryFn: ({ pageParam }) =>
        api.getIssueEvents(
          issueKey,
          pageParam === null
            ? { exclude_types: HISTORY_EXCLUDED_TYPES, limit: PAGE, order: "desc" }
            : { before: pageParam, exclude_types: HISTORY_EXCLUDED_TYPES, limit: PAGE }
        ),
      // Merging an event into page 0 can make a full response longer than the server's page.
      getNextPageParam: (page) => (page.length >= PAGE ? page.at(-1)?.seq : undefined),
      // A refetch predating an event held in page 0 must not take that event back.
      structuralSharing: (current, incoming) =>
        replaceEqualDeep(
          current,
          mergeEventPages(current as EventPages | undefined, incoming as EventPages)
        ),
    }),
    // Threads carry seq 0; Conversation shares this boundary, not the filtered history log.
    unreadBoundary: {
      ...issueUnreadBoundaryQuery(issueKey, visitMark),
      enabled: visitMark > 0 && lastSeq > visitMark,
    },
    // Only catch-up and Retry read runs. No independent mount fetch or automatic retry.
    runs: { ...issueStepsQuery(issueKey), enabled: false, retry: false },
    handoffs: handoffsQuery(issueKey),
  };
}

/** Keeps the owner's snapshot stable when an observer replaces only unread result fields. */
function historyResult<TResult extends QueryObserverResult>(observer: {
  readonly options: {
    readonly notifyOnChangeProps?: NotifyOnChangeProps;
    readonly throwOnError?: unknown;
  };
  getCurrentResult(): TResult;
  trackResult(
    result: TResult,
    onPropTracked?: (key: keyof QueryObserverResult) => void
  ): QueryObserverResult;
}) {
  const accessed = new Map<PropertyKey, unknown>();
  let previous = observer.getCurrentResult();
  let result = previous;
  let resultSource: TResult | undefined;
  let resultPolicy: NotifyOnChangeProps;
  return {
    getResult: (): TResult => {
      const next = observer.getCurrentResult();
      const policy = observer.options.notifyOnChangeProps;
      if (next !== resultSource || policy !== resultPolicy) {
        resultSource = next;
        resultPolicy = policy;
        result = policy
          ? next
          : (observer.trackResult(next, (key) => {
              if (!accessed.has(key)) accessed.set(key, Reflect.get(next, key));
            }) as TResult);
      }
      return result;
    },
    update: (): boolean => {
      const next = observer.getCurrentResult();
      const policy = observer.options.notifyOnChangeProps;
      const included = typeof policy === "function" ? policy() : policy;
      let changed = false;
      if (included === "all" || (!included && accessed.size === 0)) {
        changed = next !== previous;
      } else if (included) {
        for (const key of included) {
          if (Reflect.get(next, key) !== Reflect.get(previous, key)) {
            changed = true;
            break;
          }
        }
      } else {
        for (const [key, value] of accessed) {
          if (Reflect.get(next, key) !== value) {
            changed = true;
            break;
          }
        }
      }
      if (observer.options.throwOnError && next.error !== previous.error) changed = true;
      previous = next;
      if (changed) {
        for (const key of accessed.keys()) accessed.set(key, Reflect.get(next, key));
      }
      return changed;
    },
  };
}

/** One history's disabled query observers, prepared before Details opens. Opening activates
 *  them; the busy place, entries and takeover keep those same observers. */
function prepareHistoryReads(queryClient: QueryClient, issueKey: string): HistoryReadOwner {
  let active = false;
  let options = historyReadOptions(issueKey, 0, 0);
  const log = new InfiniteQueryObserver(queryClient, { ...options.log, enabled: false });
  const unreadBoundary = new QueryObserver(queryClient, {
    ...options.unreadBoundary,
    enabled: false,
  });
  const runs = new QueryObserver(queryClient, options.runs);
  const handoffs = new QueryObserver(queryClient, { ...options.handoffs, enabled: false });
  const listeners = new Set<() => void>();
  const handoffsResult = historyResult<HistoryReads["handoffs"]>(handoffs);
  const logResult = historyResult<HistoryReads["log"]>(log);
  const runsResult = historyResult<HistoryReads["runs"]>(runs);
  // Read the latest raw result when a consumer renders, including fields it starts reading
  // after an otherwise unread change. TanStack still tracks those accesses on each observer.
  const snapshot = (unreadFrom: string | undefined): HistoryReads => ({
    get handoffs() {
      return handoffsResult.getResult();
    },
    get log() {
      return logResult.getResult();
    },
    get runs() {
      return runsResult.getResult();
    },
    unreadFrom,
  });
  let current = snapshot(
    unreadBoundary.trackResult(unreadBoundary.getCurrentResult()).data?.[0]?.created_at
  );
  const publish = () => {
    // updateResult replaces raw results even when its tracked-property filter stays quiet.
    // Configure and notifications from another read must not publish that hidden metadata.
    const handoffsChanged = handoffsResult.update();
    const logChanged = logResult.update();
    const runsChanged = runsResult.update();
    const unreadFrom = unreadBoundary.trackResult(unreadBoundary.getCurrentResult()).data?.[0]
      ?.created_at;
    if (!handoffsChanged && !logChanged && !runsChanged && unreadFrom === current.unreadFrom) {
      return;
    }
    current = snapshot(unreadFrom);
    for (const listener of listeners) listener();
  };
  // Later answers keep TanStack's notification scheduling. Only the promises registered for
  // a press's first history commit publish in their own answer microtasks below.
  const notified = notifyManager.batchCalls(publish);
  const configure = () => {
    log.setOptions({ ...options.log, enabled: active });
    unreadBoundary.setOptions({
      ...options.unreadBoundary,
      enabled: active && options.unreadBoundary.enabled,
    });
    runs.setOptions(options.runs);
    handoffs.setOptions({ ...options.handoffs, enabled: active });
  };
  let subscriptions: (() => void)[] | undefined;
  let stopCatchUp: (() => void) | undefined;
  const setActive: HistoryReadOwner["setActive"] = (nextActive, open, holdRead) => {
    const starting = nextActive && subscriptions === undefined;
    active = nextActive;
    if (active && subscriptions === undefined) {
      // A closed history may have expired from the cache. Rebind before public onSubscribe
      // applies the normal mount policy, rather than enabling a disabled fetching observer.
      configure();
      subscriptions = [
        log.subscribe(notified),
        unreadBoundary.subscribe(notified),
        runs.subscribe(notified),
        handoffs.subscribe(notified),
      ];
      publish();
    }
    if (active && open) {
      stopCatchUp ??= catchUpSteps(queryClient, issueKey);
    } else {
      stopCatchUp?.();
      stopCatchUp = undefined;
    }
    if (!active && subscriptions !== undefined) {
      for (const stop of subscriptions) stop();
      subscriptions = undefined;
      configure();
    }
    if (starting && holdRead !== undefined) {
      // Join the query's existing promise directly. Observer.refetch also rebuilds options,
      // updates results and chains a second observer fetch, none of which starts another read.
      // The log is required: the history never commits its first page empty while it is out.
      const cache = queryClient.getQueryCache();
      for (const queryKey of [
        options.log.queryKey,
        options.runs.queryKey,
        options.handoffs.queryKey,
      ]) {
        const query = cache.find({ exact: true, queryKey });
        if (query?.state.fetchStatus !== "idle" && query?.promise !== undefined) {
          holdRead(query.promise.then(publish, publish), queryKey === options.log.queryKey);
        }
      }
    }
  };
  return {
    getSnapshot: () => current,
    subscribe: (listener: () => void) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    update: (lastSeq: number, visitMark: number) => {
      options = historyReadOptions(issueKey, lastSeq, visitMark);
      configure();
      publish();
    },
    setActive,
  };
}

/** Keeps prepared inputs committed, and releases the opening's observers and catch-up together. */
export function useHistoryReads(issue: IssueDetails, visitMark: number): HistoryReadOwner {
  const queryClient = useQueryClient();
  const issueKey = issue.key;
  const reads = useMemo(() => prepareHistoryReads(queryClient, issueKey), [issueKey, queryClient]);
  useLayoutEffect(() => {
    reads.update(issue.last_seq, visitMark);
  }, [issue.last_seq, reads, visitMark]);
  useLayoutEffect(() => () => reads.setActive(false, false), [reads]);
  return reads;
}
