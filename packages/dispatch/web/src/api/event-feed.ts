import type { AuthenticatedUser, DispatchEvent } from "@legion/contracts";
import { isEventType } from "@legion/contracts/dispatch-api-constants";
import {
  focusManager,
  type QueryClient,
  type QueryState,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect } from "react";
import { invalidateGitHubSnippets } from "../features/refs/github-snippets";
import {
  markPendingAskThreadInvalidation,
  markPendingAskThreadsOnIssue,
} from "./ask-thread-freshness";
import { markCorrectedPost } from "./corrected-post";
import { reaskHeldCredentialList } from "./credential-pending";
import { requireEventReload } from "./event-compatibility";
import {
  accessChangeReads,
  askThreadsIssue,
  eventRefreshTargets,
  lostConnectionReads,
  readsAfterGap,
  readsKeptWhileDrawn,
  unknownEventTargets,
} from "./event-refresh";
import { liveSocketFor } from "./live-socket";
import { inboxKey } from "./queries";
import { countHeldRefreshes, TEST_HOOKS } from "./query-activity";
import { DispatchQueryClient, hearLiveEvent, signedInLogin } from "./query-client";
import {
  forgetUndrawnReads,
  type RefreshTarget,
  refreshOnFocus,
  refreshQueries,
  trackQueryFetches,
} from "./query-refresh";
import { backgroundRead, readingAs } from "./read-purpose";

export interface EventPages {
  pageParams: unknown[];
  pages: DispatchEvent[][];
}

export function mergeEventPages(current: EventPages | undefined, incoming: EventPages): EventPages {
  const cached = current?.pages[0];
  const fetched = incoming.pages[0];
  if (cached === undefined || fetched === undefined) {
    return incoming;
  }
  const fetchedHead = fetched[0]?.seq ?? 0;
  const newer = cached.filter((event) => event.seq > fetchedHead);
  if (newer.length === 0) {
    return incoming;
  }
  return { ...incoming, pages: [[...newer, ...fetched], ...incoming.pages.slice(1)] };
}

export function prependEventToLog(queryClient: QueryClient, event: DispatchEvent): void {
  if (event.issue_key === null) {
    return;
  }
  queryClient.setQueryData<EventPages>(["events", event.issue_key], (current) => {
    if (current === undefined) {
      return current;
    }
    const first = current.pages[0] ?? [];
    if (event.seq <= (first[0]?.seq ?? 0)) {
      return current;
    }
    return {
      ...current,
      pages: [[event, ...first], ...current.pages.slice(1)],
    };
  });
}

export const BATCH_WINDOW_MS = 100;

const INBOX_FOCUS_WAIT_MS = BATCH_WINDOW_MS * 2;

export const WHOLE_CACHE_REFRESH_MS = 5_000;

export function markAskThreadsSeededByAnInFlightInbox(
  queryClient: QueryClient,
  targets: readonly RefreshTarget[],
  issue: string | null
): void {
  if (queryClient.isFetching({ queryKey: inboxKey }) === 0) {
    return;
  }
  for (const { queryKey } of targets) {
    if (
      queryKey[0] === "ask-thread" &&
      typeof queryKey[1] === "string" &&
      queryClient.getQueryState(queryKey) === undefined
    ) {
      markPendingAskThreadInvalidation(queryClient, queryKey[1]);
    }
  }
  if (issue !== null) {
    markPendingAskThreadsOnIssue(queryClient, issue);
  }
}

function dedupeRefreshTargets(targets: readonly RefreshTarget[]): RefreshTarget[] {
  const seen = new Set<string>();
  return targets.filter((target) => {
    if (target.when !== undefined || target.matchesKey !== undefined) {
      return true;
    }
    const key = `${target.exact === true} ${JSON.stringify(target.queryKey)}`;
    if (seen.has(key)) {
      return false;
    }
    seen.add(key);
    return true;
  });
}

function awaitsAnswer(read: QueryState | undefined): boolean {
  return read?.data === undefined || read.status === "error" || read.fetchStatus !== "idle";
}

function eventPosition(id: string): bigint | null {
  return /^\d+$/.test(id) ? BigInt(id) : null;
}

export function useEventFeed({
  wholeCacheRefreshMs = WHOLE_CACHE_REFRESH_MS,
}: {
  wholeCacheRefreshMs?: number;
} = {}): void {
  const queryClient = useQueryClient();

  useEffect(() => {
    const live = liveSocketFor(queryClient);
    const signedIn = queryClient.getQueryData<AuthenticatedUser>(["whoami"]);
    let cursor = signedIn === undefined ? null : eventPosition(signedIn.event_head);
    let flush: number | undefined;
    let pendingAll = false;
    let accessChanged = false;
    let lastWholeCacheRefresh = Number.NEGATIVE_INFINITY;
    let wholeCacheTrailing: number | undefined;
    let pending: RefreshTarget[] = [];
    let named: RefreshTarget[] = [];
    trackQueryFetches(queryClient);
    const uncount = TEST_HOOKS
      ? countHeldRefreshes(
          queryClient,
          () => (flush === undefined ? 0 : 1) + (wholeCacheTrailing === undefined ? 0 : 1)
        )
      : undefined;

    const scheduleFlush = () => {
      if (flush !== undefined) {
        return;
      }
      flush = window.setTimeout(() => {
        flush = undefined;
        const targets = pendingAll ? undefined : dedupeRefreshTargets(pending);
        const ofEvents = dedupeRefreshTargets(named);
        pendingAll = false;
        pending = [];
        named = [];
        if (targets === undefined || accessChanged) live.resubscribeHidden();
        accessChanged = false;
        refreshQueries(queryClient, targets, ofEvents);
      }, BATCH_WINDOW_MS);
    };

    const refreshEverything = () => {
      if (wholeCacheTrailing !== undefined) {
        return;
      }
      const remaining = Math.max(
        0,
        wholeCacheRefreshMs - (performance.now() - lastWholeCacheRefresh)
      );
      wholeCacheTrailing = window.setTimeout(() => {
        wholeCacheTrailing = undefined;
        lastWholeCacheRefresh = performance.now();
        pendingAll = true;
        scheduleFlush();
      }, remaining);
    };

    const queueNamed = (targets: readonly RefreshTarget[]) => {
      // A discard does not wait for the batch, so no answer read before an access change stays
      // on screen for the batch window.
      const immediate = targets.filter(({ discardData }) => discardData === true);
      if (immediate.length > 0) {
        refreshQueries(queryClient, [], immediate);
      }
      named.push(...targets.filter(({ discardData }) => discardData !== true));
      scheduleFlush();
    };

    const queueUnknown = (raw: unknown) => {
      if (!pendingAll) pending.push(...unknownEventTargets(raw));
      scheduleFlush();
    };

    const stop = live.subscribeEvents({
      since: () => (cursor === null ? null : cursor.toString()),
      onGap: () => refreshQueries(queryClient, readsAfterGap),
      onStart: (since, afterGap, replayComplete) => {
        const resumed = cursor !== null;
        if (cursor === null || !replayComplete) {
          cursor = eventPosition(since);
        }
        const missedReplay = !replayComplete && (resumed || afterGap);
        if (!replayComplete) invalidateGitHubSnippets();
        if (missedReplay) {
          forgetUndrawnReads(queryClient, readsKeptWhileDrawn);
          refreshQueries(queryClient, [...lostConnectionReads, ...accessChangeReads]);
          refreshEverything();
        } else if (afterGap) {
          // `onGap` read these again while Dispatch may have been out of reach. A read that failed
          // or is still out is sent again, whether or not it kept its earlier answer.
          refreshQueries(
            queryClient,
            readsAfterGap.map((target) => ({
              ...target,
              matchesKey: (key) =>
                target.matchesKey?.(key) !== false && awaitsAnswer(queryClient.getQueryState(key)),
            }))
          );
        }
        if (!afterGap && !missedReplay) return;
        reaskHeldCredentialList(queryClient);
      },
      onEvent: (id, raw) => {
        const position = eventPosition(id);
        if (position !== null && (cursor === null || position > cursor)) {
          cursor = position;
        }
        const type =
          typeof raw === "object" && raw !== null && "type" in raw ? raw.type : undefined;
        if (typeof type !== "string" || !isEventType(type)) {
          requireEventReload();
          queueUnknown(raw);
          return;
        }
        const event = raw as DispatchEvent;
        if (event.type === "github_repository.invalidated") {
          invalidateGitHubSnippets(
            event.payload.every_repository ? undefined : event.payload.repository_ids
          );
        }
        if (event.type === "project.access_changed" || event.type === "access_group.changed") {
          accessChanged = true;
          forgetUndrawnReads(queryClient, readsKeptWhileDrawn);
        }
        const viewer = signedInLogin(queryClient);
        let targets: RefreshTarget[];
        try {
          targets = eventRefreshTargets(event, viewer);
        } catch (error) {
          console.error("event feed: an event this page cannot read", raw, error);
          requireEventReload();
          queueUnknown(raw);
          return;
        }
        try {
          prependEventToLog(queryClient, event);
          hearLiveEvent(queryClient, event, viewer);
          if (
            event.type === "ask.answered" &&
            event.issue_key !== null &&
            event.payload.state === "answered" &&
            event.payload.answer !== null &&
            queryClient instanceof DispatchQueryClient
          ) {
            queryClient.recordAskAnswer(["asks", event.issue_key], event.payload.id);
          }
          readingAs(backgroundRead(), () => markCorrectedPost(queryClient, event, viewer));
          markAskThreadsSeededByAnInFlightInbox(queryClient, targets, askThreadsIssue(event));
        } catch (error) {
          console.error("event feed: an event this page could not apply", raw, error);
        }
        queueNamed(targets);
      },
    });
    const stopFocus = focusManager.subscribe((focused) => {
      if (!focused) return;
      for (const query of queryClient.getQueryCache().findAll({ type: "active" })) {
        if (query.meta?.inboxListHalf === true) {
          refreshOnFocus(queryClient, query.queryKey, INBOX_FOCUS_WAIT_MS);
        }
      }
    });

    return () => {
      stop();
      stopFocus();
      window.clearTimeout(flush);
      window.clearTimeout(wholeCacheTrailing);
      pending = [];
      named = [];
      uncount?.();
    };
  }, [queryClient, wholeCacheRefreshMs]);
}
