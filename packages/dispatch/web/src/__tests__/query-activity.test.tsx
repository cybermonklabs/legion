import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { BATCH_WINDOW_MS, useEventFeed } from "../api/event-feed";
import { liveSocketFor } from "../api/live-socket";
import { heldEventRefreshes } from "../api/query-activity";
import { MIN_REFETCH_INTERVAL_MS, owedRefreshes } from "../api/query-refresh";
import type { DispatchEvent } from "../api/types";
import { realClock, tick } from "./fake-clock";
import { type FakeLiveSockets, installFakeLiveSockets } from "./live-socket-harness";

// The test build's activity reading (`api/query-activity.ts`) counts what the page owes before a
// load is done. From an event's frame to the start of the read it refreshes nothing is in flight,
// while the live feed holds the event for its batch window and the refresh scheduler then holds
// the read back for its one-a-second rule, so the reading counts both.

let sockets: FakeLiveSockets;

beforeEach(() => {
  sockets = installFakeLiveSockets();
});

afterEach(() => {
  sockets.restore();
});

/** Another person's change to issue CORE-1, which refreshes the page's read of it. */
const UPDATED = {
  actor: { id: "alice", kind: "user" },
  created_at: "2026-09-23T00:00:00Z",
  id: 1,
  issue_key: "CORE-1",
  notify: true,
  payload: { key: "CORE-1", title: "title-1" },
  project: "CORE",
  seq: 1,
  type: "issue.updated",
} as DispatchEvent;

test("an event's refresh is counted held, then owed, until a later read answers", async () => {
  jest.useFakeTimers();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  // The feed first, so the scheduler records when the read's first fetch began.
  const hook = renderHook(() => useEventFeed(), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    ),
  });
  let fetches = 0;
  const unsubscribe = new QueryObserver(queryClient, {
    queryFn: async () => {
      fetches += 1;
      return { key: "CORE-1" };
    },
    queryKey: ["issue", "CORE-1"],
  }).subscribe(() => {});
  const counts = () => ({
    held: heldEventRefreshes(queryClient),
    owed: owedRefreshes(queryClient),
  });
  try {
    const socket = sockets.latest();
    act(() => socket.open());
    const { sub } = socket.subscribed("events");
    act(() => socket.receive({ type: "events_start", sub, since: "0", replay_complete: true }));
    await waitFor(() => expect(fetches).toBe(1));
    expect(counts()).toEqual({ held: 0, owed: 0 });

    act(() => socket.receive({ type: "event", sub, id: String(UPDATED.id), event: UPDATED }));
    expect(counts()).toEqual({ held: 1, owed: 0 });
    await tick(BATCH_WINDOW_MS, 50);
    expect(fetches, "the read started inside the second after its first fetch").toBe(1);
    expect(counts()).toEqual({ held: 0, owed: 1 });
    await tick(MIN_REFETCH_INTERVAL_MS, 50);
    expect(fetches).toBe(2);
    expect(counts()).toEqual({ held: 0, owed: 0 });
  } finally {
    realClock();
    hook.unmount();
    unsubscribe();
    liveSocketFor(queryClient).close();
    queryClient.clear();
  }
  expect(heldEventRefreshes(queryClient), "an unmounted feed is still counted").toBe(0);
});
