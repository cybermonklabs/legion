import { afterEach, expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";

import { jump } from "../../__tests__/fake-clock";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { answerThreadReads } from "../../__tests__/send-answers";
import { ApiError } from "../../api/client";
import { myRepliesOwnerQuery, whoAmIQuery } from "../../api/queries";
import type { MyRepliesResponse, MyReplyRow } from "../../api/types";
import { replyRow as row } from "./replies-fixture";
import { useMarkThreadRead } from "./useMarkThreadRead";

afterEach(() => {
  jest.useRealTimers();
});

function unreadSet(rows: MyReplyRow[], total = rows.length): MyRepliesResponse {
  return { as_of: "2026-10-12T00:00:00Z", limit: 200, offset: 0, rows, total };
}

function Thread({ at, threadId }: { at: string | undefined; threadId: string }): ReactNode {
  const { ref } = useMarkThreadRead({
    enabled: true,
    newestShownAt: at,
    owner: { issue: "CORE-1" },
    threadId,
  });
  return (
    <p data-testid="newest" ref={ref}>
      Newest reply
    </p>
  );
}

function renderThread(set: MyRepliesResponse, props: { at: string | undefined; threadId: string }) {
  answerRequests(http.get("/api/v1/me/replies", () => Response.json(set)));
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  queryClient.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, set);
  const wrap = (node: ReactNode) => (
    <QueryClientProvider client={queryClient}>{node}</QueryClientProvider>
  );
  const view = render(wrap(<Thread {...props} />));
  return {
    rerender: (next: { at: string | undefined; threadId: string }) =>
      view.rerender(wrap(<Thread {...next} />)),
    view,
  };
}

test("a thread outside the viewer's unread set is never watched or marked", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const mark = answerThreadReads().mockResolvedValue(undefined);
  const { view } = renderThread(unreadSet([row("other-thread")]), {
    at: "2026-10-12T00:00:00Z",
    threadId: "thread-1",
  });
  try {
    const newest = view.getByTestId("newest");
    expect(screen.observed()).not.toContain(newest);
    await dwellOn(screen, newest);
    expect(mark).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    mark.mockRestore();
    screen.restore();
  }
});

test("an unread thread is marked through its newest reply once that reply dwells, once per reply", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const mark = answerThreadReads().mockResolvedValue(undefined);
  const first = "2026-10-12T00:00:00.123456Z";
  const second = "2026-10-12T00:05:00Z";
  const { rerender, view } = renderThread(unreadSet([row("thread-1")]), {
    at: first,
    threadId: "thread-1",
  });
  try {
    const newest = view.getByTestId("newest");
    expect(screen.observed()).toContain(newest);
    act(() => screen.show(newest));
    act(() => {
      jest.advanceTimersByTime(999);
    });
    expect(mark).not.toHaveBeenCalled();
    await jump(1);
    expect(mark.mock.calls).toEqual([["thread-1", { read_through: first }, keyedAttempt]]);

    act(() => screen.hide(newest));
    await dwellOn(screen, newest);
    expect(mark).toHaveBeenCalledTimes(1);

    rerender({ at: second, threadId: "thread-1" });
    await dwellOn(screen, view.getByTestId("newest"));
    expect(mark.mock.calls).toEqual([
      ["thread-1", { read_through: first }, keyedAttempt],
      ["thread-1", { read_through: second }, keyedAttempt],
    ]);
  } finally {
    view.unmount();
    mark.mockRestore();
    screen.restore();
  }
});

test("an owner with more unread threads than its set holds watches every thread", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const mark = answerThreadReads().mockResolvedValue(undefined);
  const { view } = renderThread(unreadSet([row("other-thread")], 201), {
    at: "2026-10-12T00:00:00Z",
    threadId: "thread-1",
  });
  try {
    await dwellOn(screen, view.getByTestId("newest"));
    expect(mark.mock.calls).toEqual([
      ["thread-1", { read_through: "2026-10-12T00:00:00Z" }, keyedAttempt],
    ]);
  } finally {
    view.unmount();
    mark.mockRestore();
    screen.restore();
  }
});

test("a thread with no reply shown is never watched", () => {
  const screen = installIntersectionObserver();
  const { view } = renderThread(unreadSet([row("thread-1")]), {
    at: undefined,
    threadId: "thread-1",
  });
  try {
    expect(screen.observed()).not.toContain(view.getByTestId("newest"));
  } finally {
    view.unmount();
    screen.restore();
  }
});

function renderCountedThread(answer: () => MyReplyRow[], at = "2026-10-12T00:00:00Z") {
  let reads = 0;
  const read = (): MyRepliesResponse => {
    reads += 1;
    return {
      ...unreadSet(answer()),
      as_of: new Date(Date.UTC(2026, 9, 12, 0, 1, reads)).toISOString(),
    };
  };
  answerRequests(http.get("/api/v1/me/replies", () => Response.json(read())));
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const key = myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey;
  queryClient.setQueryData(key, read());
  const counted = { draws: 0 };
  function CountedThread(): ReactNode {
    counted.draws += 1;
    const { ref } = useMarkThreadRead({
      enabled: true,
      newestShownAt: at,
      owner: { issue: "CORE-1" },
      threadId: "thread-1",
    });
    return (
      <p data-testid="newest" ref={ref}>
        Newest reply
      </p>
    );
  }
  const view = render(
    <QueryClientProvider client={queryClient}>
      <CountedThread />
    </QueryClientProvider>
  );
  return {
    counted,
    readAgain: async () => {
      const before = reads;
      await act(() => queryClient.invalidateQueries({ queryKey: key }));
      expect(reads, "the unread set was read again").toBeGreaterThan(before);
    },
    view,
  };
}

test("a read of the unread set that changes nothing of a thread draws it no second time", async () => {
  const screen = installIntersectionObserver();
  let rows = [row("thread-1"), row("other-thread")];
  const { counted, readAgain, view } = renderCountedThread(() => rows);
  try {
    expect(screen.observed()).toContain(view.getByTestId("newest"));
    const drawn = counted.draws;
    await readAgain();
    expect(counted.draws, "an unchanged row draws nothing").toBe(drawn);

    rows = [row("thread-1"), row("other-thread", { unread_count: 2 })];
    await readAgain();
    expect(counted.draws, "another thread's row draws nothing").toBe(drawn);

    rows = [row("thread-1", { unread_count: 2 }), row("other-thread", { unread_count: 2 })];
    await readAgain();
    expect(counted.draws).toBe(drawn + 1);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("a mark Dispatch refused is sent again at the next read of the unread set", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const mark = answerThreadReads()
    .mockRejectedValueOnce(new ApiError(400, { code: "MARK_INPUT", error: "refused" }))
    .mockResolvedValue(undefined);
  const { readAgain, view } = renderCountedThread(() => [row("thread-1")]);
  try {
    await dwellOn(screen, view.getByTestId("newest"));
    expect(mark).toHaveBeenCalledTimes(1);

    jest.useRealTimers();
    await readAgain();
    await waitFor(() => expect(mark).toHaveBeenCalledTimes(2));
    expect(mark.mock.calls[1]).toEqual([
      "thread-1",
      { read_through: "2026-10-12T00:00:00Z" },
      keyedAttempt,
    ]);
  } finally {
    view.unmount();
    mark.mockRestore();
    screen.restore();
  }
});
