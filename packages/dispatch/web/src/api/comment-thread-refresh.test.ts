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

/** A reply in the thread of a comment on a project document, as Dispatch publishes it: the
 *  document owns the event, so it names no issue and reaches `documentTargets`. */
const documentReply = {
  actor: { id: "bob", kind: "user" },
  artifact_id: "document-1",
  created_at: "2026-12-01T00:00:00Z",
  id: 2,
  issue_key: null,
  notify: true,
  project: "CORE",
  seq: 2,
  type: "comment.created",
  payload: {
    answers: "root",
    artifact_id: "document-1",
    id: "reply",
    issue_key: null,
    reply_to: "root",
    thread_root_id: "root",
  },
} as unknown as DispatchEvent;

const documentThread = {
  comment: { artifact_id: "document-1", id: "root", issue_key: null },
  replies: [{ id: "earlier", reply_to: "root" }],
} as CommentRead;
const documentThreadAfter = {
  comment: documentThread.comment,
  replies: [
    { id: "earlier", reply_to: "root" },
    { id: "reply", reply_to: "root" },
  ],
} as CommentRead;
const otherDocumentThread = {
  comment: { artifact_id: "document-1", id: "other", issue_key: null },
  replies: [],
};

test("a reply in a project document's thread refetches the open focused read and no other thread's", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const observer = new QueryObserver(client, {
    queryKey: ["comment", "root"],
    initialData: documentThread,
    queryFn: async () => documentThreadAfter,
    staleTime: Number.POSITIVE_INFINITY,
  });
  client.setQueryData(["comment", "other"], otherDocumentThread);
  const stop = observer.subscribe(() => {});
  try {
    refreshQueries(client, eventRefreshTargets(documentReply, "alice"));
    await waitFor(() => expect(observer.getCurrentResult().data).toEqual(documentThreadAfter));
    expect(client.getQueryState(["comment", "other"])?.isInvalidated).toBe(false);
  } finally {
    stop();
    client.clear();
  }
});

// The Inbox is on another page when the reply comes, so nothing renders the read: the event marks
// it stale, and the thread opened again reads it rather than drawing the answer cached before.
test("a reply in a project document's thread while its focused read is closed has it read again on reopening", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["comment", "root"], documentThread);
  client.setQueryData(["comment", "other"], otherDocumentThread);
  refreshQueries(client, eventRefreshTargets(documentReply, "alice"));
  const reopened = new QueryObserver(client, {
    queryKey: ["comment", "root"],
    queryFn: async () => documentThreadAfter,
    staleTime: 30_000,
  });
  const stop = reopened.subscribe(() => {});
  try {
    await waitFor(() => expect(reopened.getCurrentResult().data).toEqual(documentThreadAfter));
    expect(client.getQueryState(["comment", "other"])?.isInvalidated).toBe(false);
  } finally {
    stop();
    client.clear();
  }
});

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
