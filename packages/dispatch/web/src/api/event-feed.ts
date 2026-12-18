import { isEventType } from "@legion/contracts/dispatch-api-constants";
import { type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";

import { reaskHeldCredentialList } from "../features/credentials/pending";
import {
  markPendingAskThreadInvalidation,
  markPendingAskThreadsOnIssue,
} from "../features/inbox/ask-thread-freshness";
import { invalidateGitHubSnippets } from "../features/refs/github-snippets";

import { markCorrectedPost } from "./corrected-post";
import { requireEventReload } from "./event-compatibility";
import { askThreadsIssue, eventRefreshTargets, unknownEventTargets } from "./event-refresh";
import { liveSocketFor } from "./live-socket";
import { inboxQuery } from "./queries";
import { hearLiveEvent } from "./query-client";
import {
  type RefreshCheck,
  type RefreshTarget,
  refreshQueries,
  trackQueryFetches,
} from "./query-refresh";
import type { AuthenticatedUser, DispatchEvent } from "./types";

const inboxQueryKey = inboxQuery().queryKey;

export interface EventPages {
  pageParams: unknown[];
  pages: DispatchEvent[][];
}

/**
 * Reconciles a fetched log with the cached one. The stream prepends each event the moment it is
 * published, while the refetch its burst starts reads the log a little later - or, under load, a
 * little *earlier*: a response whose head is older than the cached head predates turns the
 * stream already delivered, and replacing the page with it would make those turns vanish until
 * the next refetch. The response is authoritative for the range it covers; the cached events
 * above its head stay in front of it. A response at or beyond the cached head replaces the page.
 */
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

// Leading window for a burst: a cold-start replay or a flurry of events on one issue is handed to
// the refresh scheduler (`api/query-refresh.ts`) as one batch, 100ms after the first event of the
// burst - later events join the pending batch but do not extend the window.
export const BATCH_WINDOW_MS = 100;

// Only an incomplete replay refreshes the whole cache. It also withdraws snippet authority.
// Repeated gaps share one leading/trailing throttle so a rolling
// restart cannot refetch everything at each reconnect. Unknown event types use the scope ids in
// their JSON instead.
// Exported for the one test that deliberately runs at the production window rather than an
// injected one, so it reads the real number instead of keeping a copy that drifts.
export const WHOLE_CACHE_REFRESH_MS = 5_000;

/**
 * How long a live room's document must stay still before the feed asks for the reads its held
 * versions start (`holdVersionReadsWhileLive`): this long after the later of its last version and
 * the last edit in its room. The server versions a room only once it has been quiet for its settle
 * delay (`DefaultSettle`, 2 s, envoy's `internal/dispatch/docs/service.go`), so the versions of a
 * run of typing with short pauses come a few seconds apart, and a reader who types on makes none at
 * all: a hold timed from the versions alone ends while the reader types, which is why edits count
 * too. 5 s with neither is a pause in which the reader has stopped, and it is the longest that the
 * reads the room does not draw lag the room's last change: the version list and the read mark it
 * sends, the issue, its comments, coverage and decisions, and the served text an ask card reads.
 */
export const LIVE_ROOM_VERSION_QUIET_MS = 5_000;

/** Per query client: each document with a live room connected on the page, with its count of
 *  rooms and when its rooms last took an edit (`Date.now()`), and what each feed does when a
 *  document's last room leaves. */
interface LiveRooms {
  readonly connected: Map<string, number>;
  readonly edited: Map<string, number>;
  readonly left: Set<(artifactId: string) => void>;
}

const liveRooms = new WeakMap<QueryClient, LiveRooms>();

function liveRoomsOf(queryClient: QueryClient): LiveRooms {
  const existing = liveRooms.get(queryClient);
  if (existing !== undefined) {
    return existing;
  }
  const rooms: LiveRooms = { connected: new Map(), edited: new Map(), left: new Set() };
  liveRooms.set(queryClient, rooms);
  return rooms;
}

/** A live room's hold on its document's version reads (`holdVersionReadsWhileLive`). */
export interface LiveRoomHold {
  /** The room took an edit, its reader's or a peer's: the held reads wait for a quiet room. */
  readonly edited: () => void;
  /** The room is no longer connected or no longer draws the current text, once: with the
   *  document's last room gone, the feed asks for what it holds at once. */
  readonly release: () => void;
}

/**
 * Tells the feed that a live room of `artifactId` is connected on this page and draws the
 * document's current text, until its `release`. Meanwhile an `artifact.version` of that document
 * refreshes nothing as it arrives: the feed holds what it asks for - the document's record (whose
 * versions the read mark sends), blocks and text, and its issue's detail, comments, coverage and
 * decisions among them - and asks for all of it once, when the document has had neither a version
 * nor an edit in its room for `LIVE_ROOM_VERSION_QUIET_MS`, or at once when its last room leaves.
 * Every other event of the document refreshes as it arrives, and so do the reads a write on the
 * page needs: an answer in an ask card reads the document again itself (`blockAnswered` in
 * `features/doc/ProofDocument.tsx`) and through its `ask.answered`, and a Keep reads the decisions
 * again through its `decision.kept`.
 */
export function holdVersionReadsWhileLive(
  queryClient: QueryClient,
  artifactId: string
): LiveRoomHold {
  const rooms = liveRoomsOf(queryClient);
  rooms.connected.set(artifactId, (rooms.connected.get(artifactId) ?? 0) + 1);
  let connected = true;
  return {
    edited: () => {
      if (connected) {
        rooms.edited.set(artifactId, Date.now());
      }
    },
    release: () => {
      if (!connected) {
        return;
      }
      connected = false;
      const count = (rooms.connected.get(artifactId) ?? 1) - 1;
      if (count > 0) {
        rooms.connected.set(artifactId, count);
        return;
      }
      rooms.connected.delete(artifactId);
      rooms.edited.delete(artifactId);
      for (const left of [...rooms.left]) {
        left(artifactId);
      }
    },
  };
}

/** One key of a document's held versions: every check their targets of that key carry, or none
 *  where one of them carried none, which reaches every query the key reaches (`refreshQueries`). */
interface HeldTarget {
  readonly exact: boolean | undefined;
  readonly queryKey: QueryKey;
  checks: RefreshCheck[] | undefined;
}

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

function targetKey({ exact, queryKey }: Pick<RefreshTarget, "exact" | "queryKey">): string {
  return `${exact === true} ${JSON.stringify(queryKey)}`;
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
    const key = targetKey(target);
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

    // The refreshes held for each document a live room draws here (`holdVersionReadsWhileLive`),
    // merged by key so that a burst of any length holds one target per key, and the timer that
    // asks for them once the document has been still for `LIVE_ROOM_VERSION_QUIET_MS`.
    const rooms = liveRoomsOf(queryClient);
    const heldVersions = new Map<
      string,
      { readonly targets: Map<string, HeldTarget>; timer: number | undefined }
    >();
    const releaseVersions = (artifactId: string) => {
      const held = heldVersions.get(artifactId);
      if (held === undefined) {
        return;
      }
      heldVersions.delete(artifactId);
      window.clearTimeout(held.timer);
      queueRefresh(
        [...held.targets.values()].map(
          ({ checks, exact, queryKey }): RefreshTarget =>
            checks === undefined
              ? { exact, queryKey }
              : {
                  exact,
                  queryKey,
                  when: (data, query, client) => checks.some((check) => check(data, query, client)),
                }
        )
      );
    };
    const holdVersion = (artifactId: string, targets: readonly RefreshTarget[]) => {
      const held = heldVersions.get(artifactId) ?? { targets: new Map(), timer: undefined };
      heldVersions.set(artifactId, held);
      for (const refresh of targets) {
        const { exact, queryKey, when } = refresh;
        const key = targetKey(refresh);
        const target = held.targets.get(key);
        if (target === undefined) {
          held.targets.set(key, {
            checks: when === undefined ? undefined : [when],
            exact,
            queryKey,
          });
        } else if (when === undefined) {
          target.checks = undefined;
        } else {
          target.checks?.push(when);
        }
      }
      window.clearTimeout(held.timer);
      held.timer = window.setTimeout(
        () => releaseWhenStill(artifactId),
        LIVE_ROOM_VERSION_QUIET_MS
      );
    };
    // The quiet time after the last version has passed: the reads go now, or the quiet time after
    // the room's last edit, if that came later. Clamped to the quiet time, so a wall clock stepped
    // backwards never holds them longer.
    const releaseWhenStill = (artifactId: string) => {
      const held = heldVersions.get(artifactId);
      const edited = rooms.edited.get(artifactId);
      const left =
        edited === undefined
          ? 0
          : Math.min(LIVE_ROOM_VERSION_QUIET_MS, edited + LIVE_ROOM_VERSION_QUIET_MS - Date.now());
      if (held === undefined || left <= 0) {
        releaseVersions(artifactId);
        return;
      }
      held.timer = window.setTimeout(() => releaseWhenStill(artifactId), left);
    };
    rooms.left.add(releaseVersions);

    const stop = liveSocketFor(queryClient).subscribeEvents({
      since: () => (cursor === null ? null : cursor.toString()),
      onStart: (since, afterGap, replayComplete) => {
        if (cursor === null) {
          cursor = eventPosition(since);
        }
        if (!replayComplete) invalidateGitHubSnippets();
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
        if (event.type === "github_repository.invalidated") {
          invalidateGitHubSnippets(
            event.payload.every_repository ? undefined : event.payload.repository_ids
          );
        }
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
        // A version of a document a live room draws here waits for the end of the burst it is
        // part of (`holdVersionReadsWhileLive`).
        if (event.type === "artifact.version" && rooms.connected.has(event.payload.artifact_id)) {
          holdVersion(event.payload.artifact_id, targets);
          return;
        }
        queueRefresh(targets);
      },
    });

    return () => {
      stop();
      window.clearTimeout(flush);
      window.clearTimeout(wholeCacheTrailing);
      pending = [];
      rooms.left.delete(releaseVersions);
      for (const { timer } of heldVersions.values()) {
        window.clearTimeout(timer);
      }
      heldVersions.clear();
    };
  }, [queryClient, wholeCacheRefreshMs]);
}
