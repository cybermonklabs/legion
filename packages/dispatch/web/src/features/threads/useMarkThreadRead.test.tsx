import { afterEach, expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import type { ReactNode } from "react";

import { jump } from "../../__tests__/fake-clock";
import { received, serve } from "../../__tests__/fake-server";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { myRepliesOwnerQuery, whoAmIQuery } from "../../api/queries";
import type { MyReplyRow, MyThreadsV2 } from "../../api/types";
import { markOf } from "../agents/marks-fixture";
import { replyRow as row } from "./replies-fixture";
import { useMarkThreadRead } from "./useMarkThreadRead";

afterEach(() => {
  jest.useRealTimers();
});

function unreadSet(rows: MyReplyRow[], total = rows.length): MyThreadsV2 {
  return { as_of: "2026-10-12T00:00:00Z", items: rows, limit: 200, offset: 0, total };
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

/** Each thread read mark the fake server received, in order: the thread it names, its body and
 *  whether it went under a key (`Idempotency-Key`), as every attempt of a press does. */
function marks() {
  return received({ method: "patch", route: "/api/v2/me/marks/{kind}/{id}" }).map(
    ({ body, idempotencyKey, params }) => ({
      body,
      keyed: idempotencyKey !== undefined,
      mark: `${params.kind}/${params.id}`,
    })
  );
}

/** The unread set and the viewer are already cached, so the hook decides at once. Each mark is
 *  answered as Dispatch answers one: with the thread's mark. */
function renderThread(set: MyThreadsV2, props: { at: string | undefined; threadId: string }) {
  // A mark that lands invalidates the owner's unread set, so the hook reads it again over HTTP;
  // the shell's answer is an empty page, which would retire a thread this test still holds
  // unread. The set under test is what that read answers, as the server's would.
  serve("get", "/api/v2/me/threads", set);
  serve("patch", "/api/v2/me/marks/{kind}/{id}", ({ params }) => markOf("thread", params.id));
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
  const { view } = renderThread(unreadSet([row("other-thread")]), {
    at: "2026-10-12T00:00:00Z",
    threadId: "thread-1",
  });
  try {
    const newest = view.getByTestId("newest");
    expect(screen.observed()).not.toContain(newest);
    await dwellOn(screen, newest);
    expect(marks()).toEqual([]);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("an unread thread is marked through its newest reply once that reply dwells, once per reply", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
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
    expect(marks()).toEqual([]);
    await jump(1);
    expect(marks()).toEqual([
      { body: { read_through: first }, keyed: true, mark: "thread/thread-1" },
    ]);

    // The same reply seen again sends nothing more.
    act(() => screen.hide(newest));
    await dwellOn(screen, newest);
    expect(marks()).toHaveLength(1);

    // A newer reply is a new mark, through its own timestamp; a mark of the same reply seen
    // again, had one gone out, would stand before it.
    rerender({ at: second, threadId: "thread-1" });
    await dwellOn(screen, view.getByTestId("newest"));
    expect(marks()).toEqual([
      { body: { read_through: first }, keyed: true, mark: "thread/thread-1" },
      { body: { read_through: second }, keyed: true, mark: "thread/thread-1" },
    ]);
  } finally {
    view.unmount();
    screen.restore();
  }
});

// The set holds the owner's first 200 unread threads; past them a thread may be unread without
// being listed, so every thread is watched and the server decides.
test("an owner with more unread threads than its set holds watches every thread", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const { view } = renderThread(unreadSet([row("other-thread")], 201), {
    at: "2026-10-12T00:00:00Z",
    threadId: "thread-1",
  });
  try {
    await dwellOn(screen, view.getByTestId("newest"));
    expect(marks()).toEqual([
      { body: { read_through: "2026-10-12T00:00:00Z" }, keyed: true, mark: "thread/thread-1" },
    ]);
  } finally {
    view.unmount();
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
