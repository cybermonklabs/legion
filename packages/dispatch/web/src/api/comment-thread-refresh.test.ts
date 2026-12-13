import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { useEventFeed } from "./event-feed";
import { eventRefreshTargets } from "./event-refresh";
import { type EventsHandlers, liveSocketFor } from "./live-socket";
import { refreshQueries } from "./query-refresh";
import type { CommentRead, DispatchEvent } from "./types";

const cases = [
  {
    name: "an edit of a descendant",
    type: "comment.edited",
    selected: "B",
    members: ["C"],
    id: "C",
    reply_to: "A",
    answers: "A",
  },
  {
    name: "a delete of a descendant",
    type: "comment.deleted",
    selected: "B",
    members: ["C"],
    id: "C",
    reply_to: "A",
    answers: "A",
  },
  {
    name: "another reader's reply to a legacy subtree member",
    type: "comment.created",
    selected: "B",
    members: ["C"],
    id: "D",
    reply_to: "A",
    answers: "C",
  },
  {
    name: "a reply to a deeply nested legacy selection",
    type: "comment.created",
    selected: "C",
    members: ["E"],
    id: "D",
    reply_to: "B",
    answers: "C",
  },
  {
    name: "a reply answering a deeply nested legacy member",
    type: "comment.created",
    selected: "C",
    members: ["E"],
    id: "D",
    reply_to: "A",
    answers: "E",
  },
] as const;

function eventOf(row: (typeof cases)[number]): DispatchEvent {
  return {
    actor: { id: "bob", kind: "user" },
    created_at: "2026-12-01T00:00:00Z",
    id: 1,
    seq: 1,
    issue_key: "CORE-1",
    project: "CORE",
    notify: true,
    type: row.type,
    payload: { id: row.id, reply_to: row.reply_to, answers: row.answers, issue_key: "CORE-1" },
  } as unknown as DispatchEvent;
}

for (const row of cases) {
  test(`${row.name} refreshes the focused comment thread and no unrelated thread`, async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const replies = row.members.map((id) => ({ id, reply_to: row.selected }));
    const before = {
      comment: { id: row.selected, reply_to: row.selected === "B" ? "A" : "B" },
      replies,
    } as CommentRead;
    const after = { ...before, replies: [...replies, { id: "updated" }] } as CommentRead;
    const observer = new QueryObserver(client, {
      queryKey: ["comment", row.selected],
      initialData: before,
      queryFn: async () => after,
      staleTime: Number.POSITIVE_INFINITY,
    });
    client.setQueryData(["comment", "unrelated"], { comment: { id: "unrelated" }, replies: [] });
    const stop = observer.subscribe(() => {});
    try {
      refreshQueries(client, eventRefreshTargets(eventOf(row), "alice"));
      expect(client.getQueryState(["comment", row.selected])?.isInvalidated).toBe(true);
      await waitFor(() => expect(observer.getCurrentResult().data).toEqual(after));
      expect(client.getQueryState(["comment", "unrelated"])?.isInvalidated).toBe(false);
    } finally {
      stop();
      client.clear();
    }
  });
}

test("an event replayed after reconnect refreshes a legacy focused thread", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  let handlers: EventsHandlers | undefined;
  const subscription = spyOn(liveSocketFor(client), "subscribeEvents").mockImplementation(
    (next) => {
      handlers = next;
      return () => {};
    }
  );
  const before = { comment: { id: "B" }, replies: [{ id: "C" }] } as CommentRead;
  const after = { ...before, replies: [{ id: "C" }, { id: "D" }] } as CommentRead;
  const observer = new QueryObserver(client, {
    queryKey: ["comment", "B"],
    initialData: before,
    queryFn: async () => after,
    staleTime: Number.POSITIVE_INFINITY,
  });
  const stop = observer.subscribe(() => {});
  const view = renderHook(() => useEventFeed(), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  try {
    expect(handlers).toBeDefined();
    await act(async () => {
      handlers?.onStart("0", false, true);
      handlers?.onStart("1", true, true);
      handlers?.onEvent("1", eventOf(cases[2]));
    });
    await waitFor(() => expect(observer.getCurrentResult().data).toEqual(after), {
      timeout: 1_000,
    });
    expect(handlers?.since()).toBe("1");
  } finally {
    view.unmount();
    stop();
    subscription.mockRestore();
    client.clear();
  }
});
