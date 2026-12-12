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
  readonly setActive: (active: boolean, open: boolean) => void;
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

/** One history's public query observers, prepared without subscribing or sending a read. The
 *  opening notification activates them; busy, entries and takeover keep those same observers. */
function prepareHistoryReads(queryClient: QueryClient, issueKey: string): HistoryReadOwner {
  let options = historyReadOptions(issueKey, 0, 0);
  const log = new InfiniteQueryObserver(queryClient, options.log);
  const unreadBoundary = new QueryObserver(queryClient, options.unreadBoundary);
  const runs = new QueryObserver(queryClient, options.runs);
  const handoffs = new QueryObserver(queryClient, options.handoffs);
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
  // An answer publishes in TanStack's notification task, as it tells every `useQuery` reader
  // (`notifyManager`), not inside the task that parses it. Answers parsed in one run of tasks
  // then draw the history once, after every task scheduled before the first of them, such as
  // the next stage of a press's opening (`DETAILS_STAGES`). Activation and `update` publish at
  // once.
  const notified = notifyManager.batchCalls(publish);
  const configure = () => {
    log.setOptions(options.log);
    unreadBoundary.setOptions(options.unreadBoundary);
    runs.setOptions(options.runs);
    handoffs.setOptions(options.handoffs);
  };
  let subscriptions: (() => void)[] | undefined;
  let stopCatchUp: (() => void) | undefined;
  const setActive = (active: boolean, open: boolean) => {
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
    if (!active) {
      for (const stop of subscriptions ?? []) stop();
      subscriptions = undefined;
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
