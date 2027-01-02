import { expect, setSystemTime, spyOn } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { QueryClient, QueryClientProvider, type QueryKey, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { markCorrectedPost } from "../api/corrected-post";
import { useEventFeed } from "../api/event-feed";
import { liveSocketFor } from "../api/live-socket";
import { whoAmIQuery } from "../api/queries";
import { MIN_REFETCH_INTERVAL_MS } from "../api/query-refresh";
import { tick } from "./fake-clock";
import { type FakeLiveSocket, installFakeLiveSockets } from "./live-socket-harness";

export const EDITED_AT = "2026-11-20T00:30:00Z";
export const DELETION = {
  deleted_at: "2026-11-20T01:00:00Z",
  deleted_by: { id: "alice", kind: "user" },
} as const;

let lastEvent = 0;

export function correction(
  kind: "comment" | "message",
  id: string,
  edited: boolean,
  payload: Record<string, unknown> = {}
): DispatchEvent {
  lastEvent += 1;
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

export interface CorrectionFeed {
  start(): void;
  receive(event: DispatchEvent): void;
  deliver(event: DispatchEvent, failing: readonly QueryKey[]): Promise<void>;
  restore(): void;
}

export function correctionFeed(
  client: QueryClient,
  { fakeClock = false }: { fakeClock?: boolean } = {}
): CorrectionFeed {
  const sockets = installFakeLiveSockets();
  let subscription: { socket: FakeLiveSocket; sub: string } | undefined;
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
      if (!fakeClock) setSystemTime(Date.now() + MIN_REFETCH_INTERVAL_MS);
      receive(event);
      if (fakeClock) await tick(2 * MIN_REFETCH_INTERVAL_MS);
      await waitFor(() => expect(failures(failing)).toEqual(before.map((count) => count + 1)));
      await waitFor(() => expect(client.isFetching()).toBe(0));
    },
    restore() {
      liveSocketFor(client).close();
      sockets.restore();
      if (!fakeClock) setSystemTime();
    },
  };
}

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
