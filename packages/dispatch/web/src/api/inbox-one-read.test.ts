import { afterEach, expect, spyOn, test } from "bun:test";
import type { DispatchEvent, InboxRow, MyReplyRow } from "@legion/contracts";
import type { MeInbox, MeInboxEntry } from "@legion/contracts/dispatch-api-v2";
import {
  focusManager,
  QueryClient,
  QueryClientProvider,
  QueryObserver,
} from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { labelsKnown } from "../features/inbox/inbox-filter-fields";
import { issueAsk } from "../features/inbox/inbox-fixture";
import { type InboxListRow, rowLabels } from "../features/inbox/list-row";
import { replyRow } from "../features/threads/replies-fixture";
import { ApiError, api } from "./client";
import { useEventFeed } from "./event-feed";
import { eventRefreshTargets } from "./event-refresh";
import { inboxAsksOf, inboxThreadsOf } from "./inbox-one-read";
import { liveSocketFor } from "./live-socket";
import { inboxQuery, inboxThreadsQuery, myInboxCountQuery } from "./queries";
import { refreshQueries, trackQueryFetches } from "./query-refresh";

const restores: { mockRestore(): void }[] = [];
afterEach(() => {
  for (const spy of restores.splice(0)) spy.mockRestore();
});

function answerOf(
  asks: readonly InboxRow[],
  threads: readonly ReturnType<typeof replyRow>[]
): MeInbox {
  const items: MeInboxEntry[] = [
    ...asks.map(
      (ask): MeInboxEntry => ({
        ask: ask as unknown as MeInboxEntry["ask"],
        at: ask.created_at,
        kind: "ask",
        labels: [],
        type: "question",
      })
    ),
    ...threads.map(
      (thread): MeInboxEntry => ({
        at: thread.reply?.created_at ?? "",
        kind: "thread",
        labels: [],
        thread: thread as unknown as MeInboxEntry["thread"],
        type: "thread",
      })
    ),
  ];
  const unread = threads.filter((thread) => thread.unread).length;
  return {
    counts: {
      asks_waiting: asks.length,
      by_type: {},
      needs_you: asks.length + unread,
      plans_waiting: 0,
      threads_unread: unread,
    },
    items,
    total: items.length,
  };
}

test("one response of the one read fills the asks and the threads, and the count", async () => {
  const ask = issueAsk({ id: "ask-1" });
  const thread = replyRow("thread-1");
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue({
    answer: answerOf([ask], [thread]),
    asOf: "2026-12-20T00:00:00Z",
  });
  restores.push(getMyInbox);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  const [asks, threads] = await Promise.all([
    client.fetchQuery(inboxQuery()),
    client.fetchQuery(inboxThreadsQuery()),
  ]);

  expect(getMyInbox).toHaveBeenCalledTimes(1);
  expect(getMyInbox).toHaveBeenCalledWith({});
  expect(asks.map((row) => row.id)).toEqual(["ask-1"]);
  expect(threads.rows?.map((row) => row.thread_id)).toEqual(["thread-1"]);
  expect(threads.as_of).toBe("2026-12-20T00:00:00Z");
  const counts: unknown = client.getQueryData(myInboxCountQuery().queryKey);
  expect(counts).toEqual({
    asks_waiting: 1,
    by_type: {},
    needs_you: 2,
    plans_waiting: 0,
    threads_unread: 1,
  });
});

test("an older server's answer without labels draws its rows as before and offers no Labels field", async () => {
  const ask = issueAsk({ id: "ask-1" });
  const thread = replyRow("thread-1");
  const answer = answerOf([ask], [thread]);
  const older: MeInbox = {
    ...answer,
    items: (answer.items ?? []).map(({ labels: _notSent, ...entry }) => entry as MeInboxEntry),
  };
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue({
    answer: older,
    asOf: "2026-12-20T00:00:00Z",
  });
  restores.push(getMyInbox);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  const [asks, threads] = await Promise.all([
    client.fetchQuery(inboxQuery()),
    client.fetchQuery(inboxThreadsQuery()),
  ]);

  expect(asks).toEqual([ask]);
  expect(threads.rows).toEqual([thread]);
  const rows: InboxListRow[] = [
    { ask: asks[0] as InboxRow, kind: "ask" },
    { kind: "thread", thread: threads.rows?.[0] as MyReplyRow },
  ];
  expect(rows.map(rowLabels)).toEqual([undefined, undefined]);
  expect(labelsKnown(rows, false)).toBe(false);
});

test("a newer server's empty labels are a row without labels, and the Labels field stands", () => {
  const ask = issueAsk({ id: "ask-1" });
  const thread = replyRow("thread-1");
  const read = { answer: answerOf([ask], [thread]), asOf: "2026-12-20T00:00:00Z" };
  const rows: InboxListRow[] = [
    ...inboxAsksOf(read.answer).map((row): InboxListRow => ({ ask: row, kind: "ask" })),
    ...(inboxThreadsOf(read).rows ?? []).map(
      (row): InboxListRow => ({ kind: "thread", thread: row })
    ),
  ];
  expect(rows.map(rowLabels)).toEqual([[], []]);
  expect(labelsKnown(rows, false)).toBe(true);
});

test("an Assignee choice reads its own waiting_on, and the threads join that one request", async () => {
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue({
    answer: answerOf([issueAsk({ id: "ask-bob" })], [replyRow("thread-1")]),
    asOf: "2026-12-20T00:00:00Z",
  });
  restores.push(getMyInbox);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  await Promise.all([client.fetchQuery(inboxQuery("bob")), client.fetchQuery(inboxThreadsQuery())]);

  expect(getMyInbox.mock.calls).toEqual([[{ waiting_on: "bob" }]]);
});

test("a person nobody signed in with waits on nothing: no asks, and the threads and counts are the reader's own", async () => {
  const thread = replyRow("thread-1");
  const getMyInbox = spyOn(api, "getMyInbox").mockImplementation(async (query = {}) => {
    if (query.waiting_on === "carol") {
      throw new ApiError(400, { code: "ASSIGNEE_NOT_ALLOWED", error: "carol has not signed in" });
    }
    return {
      answer: answerOf([issueAsk({ id: "ask-own" })], [thread]),
      asOf: "2026-12-20T00:00:00Z",
    };
  });
  restores.push(getMyInbox);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  const [asks, threads] = await Promise.all([
    client.fetchQuery(inboxQuery("carol")),
    client.fetchQuery(inboxThreadsQuery()),
  ]);

  expect(asks).toEqual([]);
  expect(threads.rows?.map((row) => row.thread_id)).toEqual(["thread-1"]);
  expect(getMyInbox.mock.calls).toEqual([[{ waiting_on: "carol" }], [{}]]);
  const counts: unknown = client.getQueryData(myInboxCountQuery().queryKey);
  expect(counts).toMatchObject({ asks_waiting: 1, plans_waiting: 0, threads_unread: 1 });
});

test("any other refusal of a person's read is the read's refusal", async () => {
  const getMyInbox = spyOn(api, "getMyInbox").mockRejectedValue(
    new ApiError(503, { code: "TEST_REFUSED" })
  );
  restores.push(getMyInbox);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  await expect(client.fetchQuery(inboxQuery("bob"))).rejects.toMatchObject({
    code: "TEST_REFUSED",
  });
  expect(getMyInbox).toHaveBeenCalledTimes(1);
});

test.each([
  ["older than the page's staleness", 31_000, 1],
  ["fresher than the page's staleness", 1_000, 0],
] as const)(
  "a count %s: a mount reads nothing, and a focus reads it again only when it is old",
  async (_age, ageMs, reads) => {
    const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue({
      answer: answerOf([], []),
      asOf: "2026-12-20T00:00:00Z",
    });
    restores.push(getMyInbox);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(
      myInboxCountQuery().queryKey,
      { asks_waiting: 1, by_type: {}, needs_you: 1, plans_waiting: 0, threads_unread: 0 },
      { updatedAt: Date.now() - ageMs }
    );
    const stop = new QueryObserver(client, myInboxCountQuery()).subscribe(() => {});
    client.mount();
    try {
      await Promise.resolve();
      expect(getMyInbox).not.toHaveBeenCalled();
      focusManager.setFocused(false);
      focusManager.setFocused(true);
      await client.resumePausedMutations();
      expect(client.isFetching({ queryKey: myInboxCountQuery().queryKey })).toBe(reads);
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(getMyInbox.mock.calls).toEqual(reads === 0 ? [] : [[{ shape: "counts" }]]);
    } finally {
      client.unmount();
      stop();
      focusManager.setFocused(undefined);
    }
  }
);

test("an answer's event reads both halves again in one request, and both show the answer", async () => {
  const ask = issueAsk({ id: "ask-1" });
  const answeredThread = replyRow("ask-1", { kind: "ask", unread: true });
  const getMyInbox = spyOn(api, "getMyInbox")
    .mockResolvedValueOnce({ answer: answerOf([ask], []), asOf: "2026-12-20T00:00:00Z" })
    .mockResolvedValueOnce({
      answer: answerOf([], [answeredThread]),
      asOf: "2026-12-20T00:01:00Z",
    });
  restores.push(getMyInbox);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const asksObserver = new QueryObserver(client, inboxQuery());
  const threadsObserver = new QueryObserver(client, inboxThreadsQuery());
  const stops = [asksObserver.subscribe(() => {}), threadsObserver.subscribe(() => {})];
  try {
    await waitFor(() =>
      expect(asksObserver.getCurrentResult().data?.map((row) => row.id)).toEqual(["ask-1"])
    );
    expect(getMyInbox).toHaveBeenCalledTimes(1);

    const answered = {
      actor: { id: "alice", kind: "user" },
      created_at: "2026-12-20T00:00:30Z",
      id: 2,
      issue_key: "CORE-1",
      notify: true,
      payload: { id: "ask-1", kind: "question", thread_logins: ["alice"] },
      project: "CORE",
      seq: 2,
      type: "ask.answered",
    } as unknown as DispatchEvent;
    refreshQueries(client, eventRefreshTargets(answered, "alice"));

    await waitFor(() => expect(asksObserver.getCurrentResult().data).toEqual([]));
    await waitFor(() =>
      expect(threadsObserver.getCurrentResult().data?.rows?.map((row) => row.thread_id)).toEqual([
        "ask-1",
      ])
    );
    expect(getMyInbox).toHaveBeenCalledTimes(2);
    const counts: unknown = client.getQueryData(myInboxCountQuery().queryKey);
    expect(counts).toMatchObject({
      asks_waiting: 0,
      plans_waiting: 0,
      threads_unread: 1,
    });
  } finally {
    for (const stop of stops) stop();
  }
});

async function readInboxHalvesApart(client: QueryClient) {
  const asks = inboxQuery("bob");
  const threads = inboxThreadsQuery();
  trackQueryFetches(client);
  const now = Date.now.bind(Date);
  const clock = spyOn(Date, "now").mockImplementation(() => now() - 600);
  try {
    const oldAsks = await client.fetchQuery(asks);
    clock.mockImplementation(() => now() - 300);
    const oldThreads = await client.fetchQuery(threads);
    return { asks, oldAsks, oldThreads, threads };
  } finally {
    clock.mockRestore();
  }
}

test("showing the Inbox joins its stale threads with an ask refresh owed while hidden", async () => {
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue({
    answer: answerOf([issueAsk({ id: "ask-bob" })], [replyRow("thread-1")]),
    asOf: "2026-12-20T00:00:00Z",
  });
  restores.push(getMyInbox);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const { asks, oldAsks, oldThreads, threads } = await readInboxHalvesApart(client);
  const old = Date.now() - 31_000;
  client.setQueryData(asks.queryKey, oldAsks, { updatedAt: old });
  client.setQueryData(threads.queryKey, oldThreads, { updatedAt: old });
  getMyInbox.mockClear();
  const stopAsks = new QueryObserver(client, { ...asks, refetchOnMount: false }).subscribe(
    () => {}
  );
  const stopThreads = new QueryObserver(client, { ...threads, refetchOnMount: false }).subscribe(
    () => {}
  );
  const subscribe = spyOn(liveSocketFor(client), "subscribeEvents").mockReturnValue(() => {});
  restores.push(subscribe);
  const feed = renderHook(() => useEventFeed(), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  try {
    focusManager.setFocused(false);
    refreshQueries(client, [{ queryKey: asks.queryKey, exact: true }]);
    expect(getMyInbox).not.toHaveBeenCalled();
    focusManager.setFocused(true);
    await waitFor(() => {
      expect(client.getQueryState(asks.queryKey)?.dataUpdatedAt).toBeGreaterThan(old);
      expect(client.getQueryState(threads.queryKey)?.dataUpdatedAt).toBeGreaterThan(old);
    });
    expect(getMyInbox.mock.calls).toEqual([[{ waiting_on: "bob" }]]);
  } finally {
    feed.unmount();
    stopAsks();
    stopThreads();
    client.clear();
    focusManager.setFocused(undefined);
  }
});

test("focus updates both active Inbox halves and the count with one list read", async () => {
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue({
    answer: answerOf([issueAsk({ id: "ask-bob" })], [replyRow("thread-1", { unread: true })]),
    asOf: "2026-12-20T00:00:00Z",
  });
  restores.push(getMyInbox);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const { asks, oldAsks, oldThreads, threads } = await readInboxHalvesApart(client);
  const count = myInboxCountQuery(client);
  const old = Date.now() - 31_000;
  client.setQueryData(asks.queryKey, oldAsks, { updatedAt: old });
  client.setQueryData(threads.queryKey, oldThreads, { updatedAt: old });
  client.setQueryData(count.queryKey, answerOf([], []).counts, { updatedAt: old });
  const stops = [
    new QueryObserver(client, { ...asks, refetchOnMount: false }).subscribe(() => {}),
    new QueryObserver(client, { ...threads, refetchOnMount: false }).subscribe(() => {}),
    new QueryObserver(client, count).subscribe(() => {}),
  ];
  const subscribe = spyOn(liveSocketFor(client), "subscribeEvents").mockReturnValue(() => {});
  restores.push(subscribe);
  const feed = renderHook(() => useEventFeed(), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  client.mount();
  try {
    getMyInbox.mockClear();
    focusManager.setFocused(false);
    focusManager.setFocused(true);
    await waitFor(() => {
      for (const key of [asks.queryKey, threads.queryKey, count.queryKey]) {
        expect(client.getQueryState(key)?.dataUpdatedAt).toBeGreaterThan(old);
      }
      expect(client.isFetching()).toBe(0);
    });
    expect(getMyInbox.mock.calls).toEqual([[{ waiting_on: "bob" }]]);
    expect(client.getQueryData(count.queryKey)).toMatchObject({
      asks_waiting: 1,
      plans_waiting: 0,
      threads_unread: 1,
    });
  } finally {
    feed.unmount();
    client.unmount();
    for (const stop of stops) stop();
    client.clear();
    focusManager.setFocused(undefined);
  }
});

test("an event gap joins the Inbox halves even when their last reads started apart", async () => {
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue({
    answer: answerOf([issueAsk({ id: "ask-bob" })], [replyRow("thread-1")]),
    asOf: "2026-12-20T00:00:00Z",
  });
  restores.push(getMyInbox);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { asks, threads } = await readInboxHalvesApart(client);
  const asksBefore = client.getQueryState(asks.queryKey)?.dataUpdatedAt ?? 0;
  const threadsBefore = client.getQueryState(threads.queryKey)?.dataUpdatedAt ?? 0;
  const stopAsks = new QueryObserver(client, { ...asks, refetchOnMount: false }).subscribe(
    () => {}
  );
  const stopThreads = new QueryObserver(client, { ...threads, refetchOnMount: false }).subscribe(
    () => {}
  );
  getMyInbox.mockClear();
  try {
    refreshQueries(client);
    await waitFor(() => {
      expect(client.getQueryState(asks.queryKey)?.dataUpdatedAt).toBeGreaterThan(asksBefore);
      expect(client.getQueryState(threads.queryKey)?.dataUpdatedAt).toBeGreaterThan(threadsBefore);
    });
    expect(getMyInbox.mock.calls).toEqual([[{ waiting_on: "bob" }]]);
  } finally {
    stopAsks();
    stopThreads();
    client.clear();
  }
});
