import { expect, jest, setSystemTime, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider, type QueryKey, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { markCorrectedPost } from "../api/corrected-post";
import { useEventFeed } from "../api/event-feed";
import { liveSocketFor } from "../api/live-socket";
import { whoAmIQuery } from "../api/queries";
import { MIN_REFETCH_INTERVAL_MS } from "../api/query-refresh";
import type { DispatchEvent } from "../api/types";
import { onFakeClock, tick } from "./fake-clock";
import { type FakeLiveSocket, installFakeLiveSockets } from "./live-socket-harness";

/** When the corrections below were made, and who deleted a post: alice, as a delete's event
 *  carries its two marks in place of the post's body. */
export const EDITED_AT = "2026-11-20T00:30:00Z";
export const DELETION = {
  deleted_at: "2026-11-20T01:00:00Z",
  deleted_by: { id: "alice", kind: "user" },
} as const;

/** The event id and sequence of the last correction built, so each one follows the last. */
let lastEvent = 0;

/** The edit (`edited`) or the delete of the `kind` post `id` on CORE-1, as the feed carries it,
 *  with `payload` beside the post's id and the correction's own marks: the edit's time, or the
 *  delete's two marks. */
export function correction(
  kind: "comment" | "message",
  id: string,
  edited: boolean,
  payload: Record<string, unknown> = {}
): DispatchEvent {
  lastEvent += 1;
  // The feed's union is wider than a correction; this is the shape its reader reads.
  return {
    actor: DELETION.deleted_by,
    artifact_id: null,
    created_at: edited ? EDITED_AT : DELETION.deleted_at,
    id: lastEvent,
    issue_key: "CORE-1",
    notify: true,
    payload: {
      id,
      issue_key: "CORE-1",
      ...payload,
      ...(edited ? { edited_at: EDITED_AT } : DELETION),
    },
    project: "CORE",
    seq: lastEvent,
    type: `${kind}.${edited ? "edited" : "deleted"}`,
  } as unknown as DispatchEvent;
}

/**
 * Sends `event`, delivered to `viewer`, as the feed does (`markCorrectedPost`), while a read of the
 * query `queryKey` is out, and asserts that the read is kept: no cancel names a key that opens
 * with `queryKey`'s first element (`comments` for a comments read), and the query is still
 * fetching on the same promise.
 */
export function expectReadKept(
  client: QueryClient,
  queryKey: QueryKey,
  event: DispatchEvent,
  viewer: string
): void {
  const [family] = queryKey;
  const query = client.getQueryCache().find({ exact: true, queryKey });
  const pending = query?.promise;
  expect(pending).toBeDefined();
  const cancel = spyOn(client, "cancelQueries");
  try {
    act(() => markCorrectedPost(client, event, viewer));

    expect(cancel.mock.calls.filter(([filters]) => filters?.queryKey?.[0] === family)).toEqual([]);
    expect(query?.promise).toBe(pending);
    expect(query?.state.fetchStatus).toBe("fetching");
  } finally {
    cancel.mockRestore();
  }
}

/** The page's event feed on a fake live socket, as `correctionFeed` drives it. */
export interface CorrectionFeed {
  /** Opens the socket the feed asked for and starts its events subscription with nothing to
   *  replay; called once the page has rendered and read what it shows. */
  start(): void;
  /** Delivers `event` on the subscription as Dispatch sends it, and returns once the feed has
   *  handled it: what the feed does at once - its cache writes, and a read such a write gives up
   *  and asks again - is done, and the refresh it batches, which waits out the batch's window, is
   *  not yet asked. */
  receive(event: DispatchEvent): void;
  /**
   * Delivers `event` on the subscription as Dispatch sends it and advances past batching and
   * refetch throttling on a fake clock. It waits until every read the page draws under each
   * of `failing` (a key prefix) has failed once more than it had, with nothing left fetching.
   */
  deliver(event: DispatchEvent, failing: readonly QueryKey[]): Promise<void>;
  /** Closes the feed's socket and puts back the real `WebSocket`. */
  restore(): void;
}

/**
 * The page's event feed (`useEventFeed`) on a fake live socket, for a row that delivers a post's
 * correction through the feed and reads what a read of the post keeps once the refetch the event
 * sends fails. Made before the page renders, since the feed
 * opens its socket on mount. A row can keep its own fake clock; otherwise delivery installs one
 * just for the event and its refetch.
 */
export function correctionFeed(client: QueryClient): CorrectionFeed {
  const sockets = installFakeLiveSockets();
  let subscription: { socket: FakeLiveSocket; sub: string } | undefined;
  let lastDeliveryAt = 0;
  // The refetches the event sends are of the reads the page draws (`refreshQueries`).
  const failures = (prefixes: readonly QueryKey[]) =>
    prefixes.flatMap((queryKey) =>
      client
        .getQueryCache()
        .findAll({ queryKey })
        .filter((query) => query.isActive())
        .map((query) => query.state.errorUpdateCount)
    );
  const receive = (event: DispatchEvent) => {
    if (subscription === undefined) throw new Error("the feed was not started");
    const { socket, sub } = subscription;
    act(() => socket.receive({ type: "event", sub, id: String(event.id), event }));
  };
  return {
    start() {
      const socket = sockets.latest();
      act(() => socket.open());
      const { sub } = socket.subscribed("events");
      act(() => socket.receive({ type: "events_start", sub, since: "0", replay_complete: true }));
      subscription = { socket, sub };
    },
    receive,
    async deliver(event, failing) {
      const before = failures(failing);
      expect(before.length, "the reads the delivery should fail are held").toBeGreaterThan(0);
      const deliver = async () => {
        receive(event);
        // Cross the batch window and the scheduler's one-refetch-per-second interval.
        await tick(2 * MIN_REFETCH_INTERVAL_MS);
        await waitFor(() => expect(failures(failing)).toEqual(before.map((count) => count + 1)));
        await waitFor(() => expect(client.isFetching()).toBe(0));
      };
      if (jest.isFakeTimers()) {
        await deliver();
      } else {
        await onFakeClock(async () => {
          // A second delivery must be later than the refetch made on the first fake clock.
          setSystemTime(Math.max(Date.now(), lastDeliveryAt) + MIN_REFETCH_INTERVAL_MS);
          await deliver();
          lastDeliveryAt = Date.now();
        });
      }
    },
    restore() {
      liveSocketFor(client).close();
      sockets.restore();
    },
  };
}

/**
 * What `read` reads of the answer the cache holds under `queryKey` before `event` and after the
 * refetch `event` sends has failed: the query is read once, answering `answer`, by a page that
 * runs the event feed (`useEventFeed`, on `correctionFeed`), and every later read of it fails.
 * `kept` is the whole answer the cache holds then, as text, so a row can check that no word of a
 * deleted post is left in any field. The event must send exactly one refetch of the query.
 */
export async function readAroundAFailedRefetch<T, R>(
  queryKey: QueryKey,
  answer: T,
  event: DispatchEvent,
  read: (answer: T | undefined) => R
): Promise<{ readonly before: R; readonly after: R; readonly kept: string }> {
  let reads = 0;
  const fetchAnswer = (): Promise<T> => {
    reads += 1;
    return reads === 1 ? Promise.resolve(answer) : Promise.reject(new Error("the read failed"));
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const feed = correctionFeed(client);
  const hook = renderHook(
    () => {
      useEventFeed();
      return useQuery({ queryFn: fetchAnswer, queryKey });
    },
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    }
  );
  try {
    await waitFor(() => expect(hook.result.current.data).toBeDefined());
    const before = read(client.getQueryData<T>(queryKey));
    feed.start();
    await feed.deliver(event, [queryKey]);
    expect(reads).toBe(2);
    return {
      after: read(client.getQueryData<T>(queryKey)),
      before,
      kept: JSON.stringify(client.getQueryData(queryKey)),
    };
  } finally {
    hook.unmount();
    feed.restore();
    client.clear();
  }
}
