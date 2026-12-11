import type { EventFeedMark } from "@legion/contracts";
import { isEventType } from "@legion/contracts/dispatch-api-constants";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";

import { reaskHeldCredentialList } from "../features/credentials/pending";
import {
  markPendingAskThreadInvalidation,
  markPendingAskThreadsOnIssue,
} from "../features/inbox/ask-thread-freshness";
import { issueProject } from "../lib/issue-key";

import { markCorrectedPost } from "./corrected-post";
import { requireEventReload } from "./event-compatibility";
import { askThreadsIssue, eventRefreshTargets, unknownEventTargets } from "./event-refresh";
import { liveSocketFor } from "./live-socket";
import { inboxQuery } from "./queries";
import { hearLiveEvent } from "./query-client";
import { type RefreshTarget, refreshQueries, trackQueryFetches } from "./query-refresh";
import type { AuthenticatedUser, DispatchEvent } from "./types";

const inboxQueryKey = inboxQuery().queryKey;

/** A log's pages as an infinite read holds them: of whole events (`DispatchEvent`), or of each
 *  event's marks alone (`EventFeedMark`, the feed's `fields=marks`). */
export interface EventPages<E = DispatchEvent> {
  pageParams: unknown[];
  pages: E[][];
}

/**
 * Reconciles a fetched log with the cached one. The stream prepends each event the moment it is
 * published, while the refetch its burst starts reads the log a little later - or, under load, a
 * little *earlier*: a response whose head is older than the cached head predates turns the
 * stream already delivered, and replacing the page with it would make those turns vanish until
 * the next refetch. The response is authoritative for the range it covers; the cached events
 * above its head stay in front of it. A response at or beyond the cached head replaces the page.
 */
export function mergeEventPages<E extends { readonly seq: number } = DispatchEvent>(
  current: EventPages<E> | undefined,
  incoming: EventPages<E>
): EventPages<E> {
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

/** `event`, an event of issue `issueKey`, as the feed's marks answer it
 *  (`GET /api/v1/issues/{key}/events?fields=marks`; `eventFeedMarks` in `api/events.go`):
 *  its id, sequence, type, actor, owner and time, and of its payload the id of
 *  the entry it names, where it names one by a string id. An issue's event names its project; one
 *  this build reads without it is of the issue's project, which the issue's key begins with. */
export function eventFeedMark(event: DispatchEvent, issueKey: string): EventFeedMark {
  const { payload } = event;
  const named =
    typeof payload === "object" && payload !== null ? Reflect.get(payload, "id") : undefined;
  return {
    actor: event.actor,
    artifact_id: event.artifact_id ?? null,
    created_at: event.created_at,
    id: event.id,
    issue_key: issueKey,
    project: event.project ?? issueProject(issueKey),
    seq: event.seq,
    type: event.type,
    ...(typeof named === "string" ? { payload: { id: named } } : {}),
  };
}

/** `current`, a log's pages, with `event` in front of its first page where it is newer than that
 *  page's newest; `current` itself where the log is not held or already holds the event. */
function withNewerEvent<E extends { readonly seq: number }>(
  current: EventPages<E> | undefined,
  event: E
): EventPages<E> | undefined {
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
}

/** Puts a published event in front of its issue's log (`["events", key]`, the Activity tab's and
 *  Threads' whole log), and, cut to its marks (`eventFeedMark`), in front of the log of marks
 *  (`["events", key, { fields: "marks" }]`, `threadEventMarksQuery`), each where it is held. */
export function prependEventToLog(queryClient: QueryClient, event: DispatchEvent): void {
  const issueKey = event.issue_key;
  if (issueKey === null) {
    return;
  }
  queryClient.setQueryData<EventPages>(["events", issueKey], (current) =>
    withNewerEvent(current, event)
  );
  queryClient.setQueryData<EventPages<EventFeedMark>>(
    ["events", issueKey, { fields: "marks" }],
    (current) =>
      current === undefined ? current : withNewerEvent(current, eventFeedMark(event, issueKey))
  );
}

// Leading window for a burst: a cold-start replay or a flurry of events on one issue is handed to
// the refresh scheduler (`api/query-refresh.ts`) as one batch, 100ms after the first event of the
// burst - later events join the pending batch but do not extend the window.
export const BATCH_WINDOW_MS = 100;

// Only an incomplete replay refreshes the whole cache, including backlink reads but not GitHub's
// own answers (`query-refresh.ts`). Repeated gaps share one leading/trailing throttle so a rolling
// restart cannot refetch everything at each reconnect. Unknown event types use the scope ids in
// their JSON instead.
// Exported for the one test that deliberately runs at the production window rather than an
// injected one, so it reads the real number instead of keeping a copy that drifts.
export const WHOLE_CACHE_REFRESH_MS = 5_000;

/**
 * An ask event that arrives while the Inbox is fetching, for a thread the cache does not hold
 * yet, is invisible to the flush: its `["ask-thread", id]` key matches nothing, and a card that
 * mounts from the landing rows seeds that thread from a body composed before the event. The
 * Inbox's own refetch once its load settles does not reach this - a card can mount from the
 * landing rows first - so the marker makes the card read the ask endpoint instead of trusting
 * the row it mounted from. An event that moves every thread on an issue (`askThreadsIssue`: a
 * claim, a release, a route change) marks the issue the same way, since its refresh reaches only
 * the threads already cached. Exported for the tests, which hold an Inbox fetch open around it.
 */
export function markAskThreadsSeededByAnInFlightInbox(
  queryClient: QueryClient,
  targets: readonly RefreshTarget[],
  issue: string | null
): void {
  if (queryClient.getQueryState(inboxQueryKey)?.fetchStatus !== "fetching") {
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

/**
 * The batch without the repeats of a target that has no `when`: events on one issue each push
 * the same targets, and every copy past the first is one more full-cache `findAll` at the flush
 * that reaches nothing the first did not. A target with a `when` always stays, since its
 * predicate cannot be compared by key. First-seen order is kept.
 */
function dedupeRefreshTargets(targets: readonly RefreshTarget[]): RefreshTarget[] {
  const seen = new Set<string>();
  return targets.filter((target) => {
    if (target.when !== undefined) {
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

/** A decimal event id, comparable; null for anything else. */
function eventPosition(id: string): bigint | null {
  return /^\d+$/.test(id) ? BigInt(id) : null;
}

/**
 * Keeps the query cache current from the workspace's event feed, one subscription on the page's
 * live socket (`api/live-socket.ts`). `wholeCacheRefreshMs` overrides the whole-cache refresh
 * throttle; the only callers that set it are tests that would otherwise have to wait out the real
 * 5 s window. Production calls this with no argument.
 */
export function useEventFeed({
  wholeCacheRefreshMs = WHOLE_CACHE_REFRESH_MS,
}: {
  wholeCacheRefreshMs?: number;
} = {}): void {
  const queryClient = useQueryClient();

  useEffect(() => {
    // The greatest event id the page has seen, which the subscription resumes after; never
    // lowered. It starts at the sign-in check's `event_head`, which every answer carries:
    // AuthGate mounts the app, and so every read the page makes, only once that answer is in, so
    // those reads hold every event at or below it, and the first subscription replays exactly
    // what committed since, which each event's own refresh targets refresh. It is read once,
    // here: a later check names a head no read of the page was made after. The cursor is null
    // only where there is no answer to read it from - no page of the app, which mounts under
    // that answer - and the feed then adopts where Dispatch starts it (`events_start`).
    const signedIn = queryClient.getQueryData<AuthenticatedUser>(["whoami"]);
    let cursor = signedIn === undefined ? null : eventPosition(signedIn.event_head);
    let flush: number | undefined;
    // `pendingAll` represents an incomplete replay and subsumes the batch's scoped targets.
    let pendingAll = false;
    // `performance.now()`, not `Date.now()`: a monotonic clock, so a backwards system-clock
    // step cannot park the throttle for the length of the step.
    let lastWholeCacheRefresh = Number.NEGATIVE_INFINITY;
    let wholeCacheTrailing: number | undefined;
    let pending: RefreshTarget[] = [];
    // Record when each query's fetches begin from now on, so the scheduler's one-a-second rule
    // holds for the first batch after the page's own loads too.
    trackQueryFetches(queryClient);

    const scheduleFlush = () => {
      if (flush !== undefined) {
        return;
      }
      flush = window.setTimeout(() => {
        flush = undefined;
        const targets = pendingAll ? undefined : dedupeRefreshTargets(pending);
        pendingAll = false;
        pending = [];
        refreshQueries(queryClient, targets);
      }, BATCH_WINDOW_MS);
    };

    /**
     * Every whole-cache refresh goes through here, whatever asked for one. A request outside the
     * window refreshes at once; one inside it schedules the single trailing refresh, which is
     * what the `setTimeout` of zero or less does for the leading edge too.
     */
    const refreshEverything = () => {
      if (wholeCacheTrailing !== undefined) {
        return;
      }
      // Clamped: any request more than one window after the last refresh - the first of a
      // page, which has none to measure from, most of all - leaves the delay negative.
      // Browsers clamp a negative timeout to zero; saying so here keeps the intent explicit and
      // the runtime from warning about it.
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

    const queueRefresh = (targets: readonly RefreshTarget[]) => {
      // A latched whole-cache refresh subsumes every target, so there is nothing to record.
      if (!pendingAll) {
        pending.push(...targets);
      }
      scheduleFlush();
    };

    const stop = liveSocketFor(queryClient).subscribeEvents({
      since: () => (cursor === null ? null : cursor.toString()),
      onStart: (since, afterGap, replayComplete) => {
        if (cursor === null) {
          cursor = eventPosition(since);
        }
        if (!afterGap) {
          return;
        }
        // Events may have committed while nothing carried the feed - or, when the first handshake
        // failed, since the page's own reads - so Dispatch queries refresh, once the
        // feed has started again (refreshing at each send would refetch everything again and
        // again while Dispatch cannot start it), unless Dispatch says this subscription replays
        // every event after the resume it was sent (`replay_complete`: a resume the log still
        // holds): those events refresh what they changed, as any other does. A resume above a
        // reset log's head says no such thing. The scheduler excludes live-owned and GitHub
        // queries: Dispatch events change neither. The refresh runs at the start itself, which
        // follows a reopen `reconnectDelayMs` (`api/live-socket.ts`) already spreads after a
        // dropped socket, so it waits no further: tabs a restart dropped together and Dispatch
        // does not replay in full refresh spread as well.
        if (!replayComplete) {
          refreshEverything();
        }
        // The one query a refresh skips: a credential list held at `null` (no broker), which a
        // server restarted since with a broker configured would now answer with a list. A
        // restart replays nothing that says so.
        reaskHeldCredentialList(queryClient);
      },
      onEvent: (id, raw) => {
        // The cursor advances before the event is read on purpose: an event this page cannot
        // read is skipped by the next resume instead of being replayed to it again.
        const position = eventPosition(id);
        if (position !== null && (cursor === null || position > cursor)) {
          cursor = position;
        }
        const type =
          typeof raw === "object" && raw !== null && "type" in raw ? raw.type : undefined;
        if (typeof type !== "string" || !isEventType(type)) {
          requireEventReload();
          queueRefresh(unknownEventTargets(raw));
          return;
        }
        // The socket hands the event over as the JSON Dispatch sent, whose type is now known.
        // `DispatchEvent`, not the route table's `Event`: the log this page keeps and every
        // reader of it (`activity-model`, `event-refresh`) narrows on the type to read the
        // payload, which the route table carries as `unknown`.
        const event = raw as DispatchEvent;
        const viewer = queryClient.getQueryData<AuthenticatedUser>(["whoami"])?.login;
        let targets: RefreshTarget[];
        try {
          targets = eventRefreshTargets(event, viewer);
        } catch (error) {
          // Even a known type can carry a payload this build cannot read. Its raw scope ids
          // remain useful; an unreadable payload is not evidence of a missing replay. The event
          // stays out of the log.
          console.error("event feed: an event this page cannot read", raw, error);
          requireEventReload();
          queueRefresh(unknownEventTargets(raw));
          return;
        }
        try {
          prependEventToLog(queryClient, event);
          // A write's own event ends its hold on its queries' reads, so the refresh this event asks
          // for, and every read after it, is asked past the hold (`hearLiveEvent`).
          hearLiveEvent(queryClient, event, viewer);
          // Written now, ahead of the batch's refresh, whose stale mark a write would clear: a
          // read of the post whose refetch fails keeps the answer this marks. The viewer tells
          // their own edit, whose own read after its save this lets land (`readAfterOwnEdit`).
          markCorrectedPost(queryClient, event, viewer);
          markAskThreadsSeededByAnInFlightInbox(queryClient, targets, askThreadsIssue(event));
        } catch (error) {
          // A fault of this page's own cache writes, not of the event, which it read: the
          // event's reads still refresh, and no newer build is announced for it.
          console.error("event feed: an event this page could not apply", raw, error);
        }
        queueRefresh(targets);
      },
    });

    return () => {
      stop();
      window.clearTimeout(flush);
      window.clearTimeout(wholeCacheTrailing);
      pending = [];
    };
  }, [queryClient, wholeCacheRefreshMs]);
}
