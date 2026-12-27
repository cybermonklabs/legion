import { expect, spyOn, test } from "bun:test";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { jump, onFakeClock, settle } from "../__tests__/fake-clock";
import { installFakeLiveSockets } from "../__tests__/live-socket-harness";
import { IssuePageReadProvider, useIssueRead } from "../features/issue/issue-page-read";
import { issue as baseIssue } from "../features/margin/margin-fixture";
import { api } from "./client";
import { liveSocketFor } from "./live-socket";
import { exposeQueryActivity } from "./query-activity";
import { trackQueryFetches } from "./query-refresh";
import type { IssueDetails } from "./types";

interface HeldRead {
  readonly startedAt: number;
  readonly signal: AbortSignal | undefined;
  readonly answer: (count: number) => void;
  readonly refuse: () => void;
}

function servedCountPage() {
  const client = new QueryClient({
    defaultOptions: {
      queries: { refetchOnWindowFocus: false, retry: false, staleTime: 30_000 },
    },
  });
  trackQueryFetches(client);
  const previousActivity = window.__dispatchQueryActivity;
  exposeQueryActivity(client, () => 0);
  const sockets = installFakeLiveSockets();
  const origin = Date.now();
  const reads: HeldRead[] = [];
  const getIssue = spyOn(api, "getIssue").mockImplementation((_key, _query, options) => {
    const response = Promise.withResolvers<IssueDetails>();
    reads.push({
      answer: (count) => response.resolve({ ...baseIssue, referenced_by_count: count }),
      refuse: () => response.reject(new Error("The issue read failed.")),
      signal: options?.signal,
      startedAt: Date.now() - origin,
    });
    return response.promise;
  });
  const view = renderHook(() => useIssueRead(baseIssue.key), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(
        QueryClientProvider,
        { client },
        createElement(IssuePageReadProvider, {
          children,
          form: "stored_or_live",
          issueKey: baseIssue.key,
        })
      ),
  });
  const socket = sockets.latest();
  act(() => socket.open());
  const sub = socket.subscribed("backlink_count").sub;

  const read = (index: number): HeldRead => {
    const pending = reads[index];
    if (pending === undefined) throw new Error(`Issue read ${index + 1} did not start.`);
    return pending;
  };

  return {
    activity: () => {
      const activity = window.__dispatchQueryActivity;
      if (activity === undefined) throw new Error("The page does not expose query activity.");
      return activity();
    },
    answer: async (index: number, count: number) => {
      let answeredAt = 0;
      await act(async () => {
        answeredAt = Date.now() - origin;
        read(index).answer(count);
        await settle();
      });
      return answeredAt;
    },
    notice: async (count?: number) => {
      let noticedAt = 0;
      await act(async () => {
        noticedAt = Date.now() - origin;
        socket.receive({ count, issue: baseIssue.key, sub, type: "backlink_count" });
        await settle();
      });
      return noticedAt;
    },
    reads,
    refuse: async (index: number) => {
      let refusedAt = 0;
      await act(async () => {
        refusedAt = Date.now() - origin;
        read(index).refuse();
        await settle();
      });
      return refusedAt;
    },
    result: view.result,
    setFocused: async (focused: boolean) => {
      let focusedAt = 0;
      await act(async () => {
        focusedAt = Date.now() - origin;
        focusManager.setFocused(focused);
        await settle();
      });
      return focusedAt;
    },
    stop: () => {
      view.unmount();
      liveSocketFor(client).close();
      client.clear();
      sockets.restore();
      getIssue.mockRestore();
      focusManager.setFocused(undefined);
      window.__dispatchQueryActivity = previousActivity;
    },
    unmount: async () => {
      await act(async () => {
        view.unmount();
        await settle();
      });
    },
  };
}

test.each([
  { counts: [7, 2], finalCount: 2, requests: 1 },
  { counts: [2, 7], finalCount: 7, requests: 2 },
])(
  "only the last of the notices during a first read decides whether it is read again ($counts)",
  async ({ counts, finalCount, requests }) => {
    await onFakeClock(async () => {
      const served = servedCountPage();
      try {
        for (const count of counts) {
          await served.notice(count);
          expect(served.activity().owed).toBe(1);
        }
        expect(served.reads).toHaveLength(1);
        expect(served.reads[0]?.signal?.aborted).toBe(false);

        await served.answer(0, 2);
        expect(served.reads).toHaveLength(requests);
        expect(served.activity().owed).toBe(0);
        if (requests === 2) await served.answer(1, 7);

        expect(served.result.current.data?.referenced_by_count).toBe(finalCount);
        await jump(1_000);
        expect(served.reads).toHaveLength(requests);
      } finally {
        served.stop();
      }
    });
  }
);

test("a count notice, and the read it waits for, start the next read without a one-second gap", async () => {
  await onFakeClock(async () => {
    const served = servedCountPage();
    try {
      await served.answer(0, 0);
      await jump(100);
      const noticedAt = await served.notice(4);
      expect(served.reads).toHaveLength(2);
      expect(served.reads[1]?.startedAt).toBe(noticedAt);
      expect(served.activity()).toEqual({ fetching: 1, mutating: 0, owed: 0, scheduled: 0 });

      await jump(100);
      await served.notice(9);
      expect(served.reads).toHaveLength(2);
      expect(served.reads[1]?.signal?.aborted).toBe(false);
      expect(served.activity().owed).toBe(1);

      await jump(100);
      const answeredAt = await served.answer(1, 4);
      expect(served.reads).toHaveLength(3);
      expect(served.reads[2]?.startedAt).toBe(answeredAt);
      expect(served.activity().owed).toBe(0);
      expect(served.result.current.data?.referenced_by_count).toBe(4);

      await served.answer(2, 9);
      expect(served.result.current.data?.referenced_by_count).toBe(9);
      expect(served.activity()).toEqual({ fetching: 0, mutating: 0, owed: 0, scheduled: 0 });
      await jump(1_000);
      expect(served.reads).toHaveLength(3);
    } finally {
      served.stop();
    }
  });
});

test("a count notice reads again after a failed re-read of a page that already shows a count", async () => {
  await onFakeClock(async () => {
    const served = servedCountPage();
    try {
      await served.answer(0, 2);
      await served.notice();
      await served.notice();
      expect(served.reads).toHaveLength(2);
      const refusedAt = await served.refuse(1);
      expect(served.reads).toHaveLength(3);
      expect(served.reads[2]?.startedAt).toBe(refusedAt);
      expect(served.result.current.data?.referenced_by_count).toBe(2);
      await served.answer(2, 9);
      expect(served.result.current.data?.referenced_by_count).toBe(9);
      expect(served.activity()).toEqual({ fetching: 0, mutating: 0, owed: 0, scheduled: 0 });
    } finally {
      served.stop();
    }
  });
});

test.each(["before the notice", "after the notice", "while the page is hidden"] as const)(
  "a count notice reads again a first load that fails %s",
  async (failure) => {
    await onFakeClock(async () => {
      const served = servedCountPage();
      try {
        let recoveryAt: number;
        if (failure === "before the notice") {
          await served.refuse(0);
          expect(served.result.current.status).toBe("error");
          expect(served.reads).toHaveLength(1);
          recoveryAt = await served.notice(7);
        } else {
          await served.notice(7);
          expect(served.reads).toHaveLength(1);
          expect(served.reads[0]?.signal?.aborted).toBe(false);
          if (failure === "while the page is hidden") await served.setFocused(false);
          const refusedAt = await served.refuse(0);
          if (failure === "while the page is hidden") {
            expect(served.result.current.status).toBe("error");
            await jump(500);
            expect(served.reads).toHaveLength(1);
            expect(served.activity()).toEqual({
              fetching: 0,
              mutating: 0,
              owed: 1,
              scheduled: 0,
            });
            recoveryAt = await served.setFocused(true);
          } else {
            recoveryAt = refusedAt;
          }
        }

        expect(served.reads).toHaveLength(2);
        expect(served.reads[1]?.startedAt).toBe(recoveryAt);
        expect(served.activity().owed).toBe(0);
        await served.answer(1, 7);
        expect(served.result.current.data?.referenced_by_count).toBe(7);
        await jump(1_000);
        expect(served.reads).toHaveLength(2);
      } finally {
        served.stop();
      }
    });
  }
);

test("hidden count notices prevent a settled reading until their one immediate read starts", async () => {
  await onFakeClock(async () => {
    const served = servedCountPage();
    try {
      await served.answer(0, 2);
      await served.setFocused(false);
      for (const count of [4, 4, 7]) {
        await served.notice(count);
        expect(served.activity()).toEqual({
          fetching: 0,
          mutating: 0,
          owed: 1,
          scheduled: 0,
        });
      }
      const activity = served.activity();
      expect({ ...activity, owed: 0 }).toEqual({
        fetching: 0,
        mutating: 0,
        owed: 0,
        scheduled: 0,
      });
      expect(activity).not.toEqual({ fetching: 0, mutating: 0, owed: 0, scheduled: 0 });
      await jump(500);
      expect(served.reads).toHaveLength(1);
      expect(served.activity().owed).toBe(1);

      const focusedAt = await served.setFocused(true);
      expect(served.reads).toHaveLength(2);
      expect(served.reads[1]?.startedAt).toBe(focusedAt);
      expect(served.activity()).toEqual({ fetching: 1, mutating: 0, owed: 0, scheduled: 0 });
      await served.answer(1, 7);
      expect(served.result.current.data?.referenced_by_count).toBe(7);
      expect(served.activity()).toEqual({ fetching: 0, mutating: 0, owed: 0, scheduled: 0 });
      await jump(1_000);
      expect(served.reads).toHaveLength(2);
    } finally {
      served.stop();
    }
  });
});

test("a notice stays owed when its in-flight read settles on a hidden page", async () => {
  await onFakeClock(async () => {
    const served = servedCountPage();
    try {
      await served.notice(7);
      expect(served.activity()).toEqual({ fetching: 1, mutating: 0, owed: 1, scheduled: 0 });
      await served.setFocused(false);
      await served.answer(0, 2);
      expect(served.activity()).toEqual({ fetching: 0, mutating: 0, owed: 1, scheduled: 0 });
      expect(served.reads).toHaveLength(1);
      await served.notice(9);
      expect(served.activity().owed).toBe(1);
      await jump(100);

      const focusedAt = await served.setFocused(true);
      expect(served.reads).toHaveLength(2);
      expect(served.reads[1]?.startedAt).toBe(focusedAt);
      expect(served.activity()).toEqual({ fetching: 1, mutating: 0, owed: 0, scheduled: 0 });
      await served.answer(1, 9);
      expect(served.result.current.data?.referenced_by_count).toBe(9);
      expect(served.activity()).toEqual({ fetching: 0, mutating: 0, owed: 0, scheduled: 0 });
      await jump(1_000);
      expect(served.reads).toHaveLength(2);
    } finally {
      served.stop();
    }
  });
});

test.each(["hidden", "in flight", "settled while hidden"] as const)(
  "stopping the page removes its notice debt while %s",
  async (waiting) => {
    await onFakeClock(async () => {
      const served = servedCountPage();
      try {
        if (waiting === "hidden") {
          await served.answer(0, 2);
          await served.setFocused(false);
          await served.notice(7);
        } else {
          await served.notice(7);
          if (waiting === "settled while hidden") {
            await served.setFocused(false);
            await served.answer(0, 2);
          }
        }
        expect(served.activity().owed).toBe(1);
        await served.unmount();
        expect(served.activity()).toEqual({ fetching: 0, mutating: 0, owed: 0, scheduled: 0 });
        await served.setFocused(true);
        if (waiting === "in flight") await served.answer(0, 2);
        await served.notice(9);
        await jump(1_000);
        expect(served.reads).toHaveLength(1);
        expect(served.activity()).toEqual({ fetching: 0, mutating: 0, owed: 0, scheduled: 0 });
      } finally {
        served.stop();
      }
    });
  }
);

test("focus keeps a hidden notice owed until its first read settles with the matching count", async () => {
  await onFakeClock(async () => {
    const served = servedCountPage();
    try {
      await served.setFocused(false);
      await served.notice(7);
      expect(served.activity()).toEqual({ fetching: 1, mutating: 0, owed: 1, scheduled: 0 });
      await served.setFocused(true);
      expect(served.activity()).toEqual({ fetching: 1, mutating: 0, owed: 1, scheduled: 0 });
      expect(served.reads).toHaveLength(1);
      expect(served.reads[0]?.signal?.aborted).toBe(false);

      await served.answer(0, 7);
      expect(served.result.current.data?.referenced_by_count).toBe(7);
      expect(served.activity()).toEqual({ fetching: 0, mutating: 0, owed: 0, scheduled: 0 });
      await jump(1_000);
      expect(served.reads).toHaveLength(1);
    } finally {
      served.stop();
    }
  });
});
