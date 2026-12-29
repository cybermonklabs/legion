import { afterEach, expect, spyOn } from "bun:test";
import type { CommentThreadPage } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, renderHook, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import { inboxQuery, myRepliesOwnerQuery, whoAmIQuery } from "../../api/queries";
import type { AskRead, CommentRead, MyReplyRow, MyReplyThreadRow } from "../../api/types";
import { dashboardRepliesQuery } from "../dashboard/unread-replies";
import askBody from "../issue-page/threads/fixtures/ask.json";
import commentBody from "../issue-page/threads/fixtures/comment-head.json";
import commentsBody from "../issue-page/threads/fixtures/comments-in.json";
import { askQuery, commentQuery } from "../refs/reference-target";
import { issueThreadRow } from "./issue-thread-rows";
import ThreadsTab from "./ThreadsTab";
import {
  issueAskThreadsQuery,
  issueCommentThreadsQuery,
  issueMessageThreadsQuery,
  useIssueThreads,
} from "./useIssueThreads";

const ISSUE = { key: "CORE-1", title: "Threads of one issue" };
const COMMENTS = (commentsBody as unknown as CommentThreadPage).threads ?? [];
const clients: QueryClient[] = [];

afterEach(() => {
  cleanup();
  for (const client of clients) client.clear();
  clients.length = 0;
});

function page<T>(threads: readonly T[], more: boolean) {
  return {
    pageParams: [null],
    pages: [
      {
        before: more ? "2026-11-26T11:38:06.000000Z,00000000-0000-0000-0000-000000000001" : null,
        remaining: more ? 10 : 0,
        threads: [...threads],
      },
    ],
  };
}

function seededClient(seed: {
  readonly asks?: readonly AskRead[];
  readonly comments?: CommentThreadPage["threads"];
  readonly more?: boolean;
  readonly replies?: readonly MyReplyRow[];
  readonly roots?: readonly CommentRead[];
}): QueryClient {
  const client = new QueryClient({
    defaultOptions: {
      queries: {
        gcTime: Number.POSITIVE_INFINITY,
        retry: false,
        staleTime: Number.POSITIVE_INFINITY,
      },
    },
  });
  clients.push(client);
  const replies = [...(seed.replies ?? [])];
  client.setQueryData(
    issueCommentThreadsQuery(ISSUE.key).queryKey,
    page(seed.comments ?? [], seed.more ?? false)
  );
  client.setQueryData(
    issueMessageThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
    page([], false)
  );
  client.setQueryData(issueAskThreadsQuery(ISSUE.key).queryKey, page([], false));
  const answer = {
    as_of: "2026-11-26T12:00:00Z",
    limit: 50,
    offset: 0,
    rows: replies,
    total: replies.length,
  };
  client.setQueryData(myRepliesOwnerQuery({ issue: ISSUE.key }).queryKey, answer);
  client.setQueryData(dashboardRepliesQuery(ISSUE.key).queryKey, answer);
  client.setQueryData(inboxQuery().queryKey, []);
  for (const read of seed.asks ?? []) client.setQueryData(askQuery(read.ask.id).queryKey, read);
  for (const read of seed.roots ?? []) {
    client.setQueryData(commentQuery(read.comment.id).queryKey, read);
  }
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return client;
}

function within(client: QueryClient) {
  return {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  };
}

function hookOf(section: "all" | "waiting", client: QueryClient) {
  return renderHook(() => useIssueThreads(ISSUE, section, "alice"), within(client)).result;
}

function readThreads(section: "all" | "waiting", seed: Parameters<typeof seededClient>[0]) {
  return hookOf(section, seededClient(seed)).current;
}

test("a first page whose threads the daemon started still offers the next page, and All says only that the loaded pages hold no thread", () => {
  const first = COMMENTS[0];
  if (first === undefined) throw new Error("the recorded page holds no comment thread");
  const daemonPage = Array.from({ length: 50 }, (_, index) => ({
    ...first,
    comment: {
      ...first.comment,
      author: { id: "legion-daemon:CORE", kind: "session" as const },
      id: `daemon-${index}`,
    },
    last_activity_at: new Date(Date.UTC(2026, 10, 26, 12) - index * 1000).toISOString(),
  }));
  const client = seededClient({ comments: daemonPage, more: true });

  const list = hookOf("all", client).current;

  expect(list.pending).toBe(false);
  expect(list.rows).toHaveLength(0);
  expect(list.more).toBeFunction();
  render(
    <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1`]}>
      <QueryClientProvider client={client}>
        <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  expect(document.querySelector("[data-issue-threads-empty]")?.textContent).toBe(
    "No threads in what is loaded"
  );
  expect(screen.getByRole("button", { name: "Show more threads" })).toBeTruthy();
  expect(screen.queryByText("No threads on this issue yet.")).toBeNull();
});

test("Waiting on me draws an unread reply's ask and comment from their own records", () => {
  const read = askBody as unknown as AskRead;
  const answered: AskRead = {
    ...read,
    ask: {
      ...read.ask,
      id: "ask-answered",
      issue_key: ISSUE.key,
      state: "answered",
      urgency: "high",
    },
  };
  const rootRead = commentBody as unknown as CommentRead;
  const resolved: CommentRead = {
    ...rootRead,
    comment: { ...rootRead.comment, id: "comment-resolved", issue_key: ISSUE.key, resolved: true },
  };
  const askReply = {
    ...issueThreadRow(ISSUE, {
      kind: "ask",
      row: {
        ...answered.ask,
        approval: undefined,
        block_artifact: undefined,
        last_activity_at: "2026-11-26T12:00:00Z",
        thread: { replies: null },
      },
    }),
    unread: true,
    unread_count: 1,
  };
  const commentReply = {
    ...issueThreadRow(ISSUE, {
      kind: "comment",
      row: { comment: resolved.comment, last_activity_at: "2026-11-26T11:00:00Z", replies: null },
    }),
    unread: true,
    unread_count: 1,
  };

  const list = readThreads("waiting", {
    asks: [answered],
    replies: [askReply, commentReply],
    roots: [resolved],
  });

  expect(list.pending).toBe(false);
  expect(list.rows.map((entry) => [entry.row.kind, entry.facts?.kind])).toEqual([
    ["thread", "ask"],
    ["thread", undefined],
  ]);
  const facts = list.rows[0]?.facts;
  expect(facts?.kind === "ask" ? [facts.ask.state, facts.ask.urgency] : []).toEqual([
    "answered",
    "high",
  ]);
  expect([...list.closed]).toEqual(["comment-resolved"]);
});

function unread(kind: "ask" | "message", id: string): MyReplyThreadRow {
  return {
    issue: ISSUE,
    kind,
    priority_from: null,
    read_through: "2026-11-26T11:00:00Z",
    ref: `/issues/${ISSUE.key}/${kind === "ask" ? "asks" : "messages"}/${id}`,
    reply: {
      author: { id: "e2e-agent", kind: "session" },
      created_at: kind === "ask" ? "2026-11-26T12:00:00Z" : "2026-11-26T11:30:00Z",
      first_line: `The reply in ${id}`,
      id: `${id}-reply`,
      kind: "reply",
    },
    resolved_priority: null,
    root_author: { id: "alice", kind: "user" },
    subject: `The thread ${id}`,
    thread_id: id,
    unread: true,
    unread_count: 1,
    version: 0,
  };
}

const UNREAD = [unread("message", "healthy-message"), unread("ask", "detail-ask")];

test("Waiting on me draws every row at once while a thread's own record is still loading, and takes that thread as open", async () => {
  const held = spyOn(api, "getAsk").mockImplementation(() => new Promise<AskRead>(() => {}));
  try {
    const list = hookOf("waiting", seededClient({ replies: UNREAD }));
    await waitFor(() => expect(held).toHaveBeenCalledWith("detail-ask"));

    expect([list.current.pending, list.current.error, list.current.detailFailed]).toEqual([
      false,
      false,
      false,
    ]);
    expect(list.current.rows.map((entry) => entry.thread.thread_id)).toEqual([
      "detail-ask",
      "healthy-message",
    ]);
    expect(list.current.closed.has("detail-ask")).toBe(false);
  } finally {
    held.mockRestore();
  }
});

test("a thread whose own record fails to load keeps every row of Waiting on me and says so in one line", async () => {
  const failed = spyOn(api, "getAsk").mockRejectedValue(new Error("server unavailable"));
  try {
    const client = seededClient({ replies: UNREAD });
    const list = hookOf("waiting", client);
    await waitFor(() => expect(failed).toHaveBeenCalledWith("detail-ask"));
    expect([list.current.pending, list.current.error]).toEqual([false, false]);
    await waitFor(() => expect(list.current.detailFailed).toBe(true));
    expect(list.current.rows.map((entry) => entry.thread.thread_id)).toEqual([
      "detail-ask",
      "healthy-message",
    ]);

    render(
      <MemoryRouter
        initialEntries={[`/issues/${ISSUE.key}/threads?threads=1&section=waiting&type=reply`]}
      >
        <QueryClientProvider client={client}>
          <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    expect(await screen.findByText("Couldn't load the state of some threads.")).toBeTruthy();
    expect(screen.queryByText("Couldn't load this issue's threads.")).toBeNull();
    expect(screen.getAllByRole("button", { name: "Retry" })).toHaveLength(1);
    expect(document.querySelector('[data-inbox-row="reply:healthy-message"]')).not.toBeNull();
  } finally {
    failed.mockRestore();
  }
});

function drawWaiting(client: QueryClient, search = ""): void {
  render(
    <MemoryRouter
      initialEntries={[`/issues/${ISSUE.key}/threads?threads=1&section=waiting${search}`]}
    >
      <QueryClientProvider client={client}>
        <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function focusedTitle(id: string): HTMLAnchorElement {
  const link = document.querySelector<HTMLAnchorElement>(`[data-inbox-row="reply:${id}"] a`);
  if (link === null) throw new Error(`the row of ${id} has no title link`);
  link.focus();
  expect(document.activeElement).toBe(link);
  return link;
}

function answered(id: string): AskRead {
  const read = askBody as unknown as AskRead;
  return { ...read, ask: { ...read.ask, id, issue_key: ISSUE.key, state: "answered" } };
}

test("a Waiting row keeps its element and the focus when its ask's own record arrives", async () => {
  const gate = Promise.withResolvers<AskRead>();
  const held = spyOn(api, "getAsk").mockImplementation(() => gate.promise);
  try {
    const client = seededClient({ replies: UNREAD });
    drawWaiting(client);
    const link = focusedTitle("detail-ask");

    await act(async () => gate.resolve(answered("detail-ask")));
    await waitFor(() =>
      expect(client.getQueryState(askQuery("detail-ask").queryKey)?.status).toBe("success")
    );

    expect(link.isConnected).toBe(true);
    expect(document.activeElement).toBe(link);
  } finally {
    held.mockRestore();
  }
});

test("a failed record read keeps every Waiting row's element and the focus", async () => {
  const gate = Promise.withResolvers<AskRead>();
  const failed = spyOn(api, "getAsk").mockImplementation(() => gate.promise);
  try {
    const client = seededClient({ replies: UNREAD });
    drawWaiting(client);
    const link = focusedTitle("healthy-message");

    await act(async () => gate.reject(new Error("server unavailable")));
    expect(await screen.findByText("Couldn't load the state of some threads.")).toBeTruthy();

    expect(link.isConnected).toBe(true);
    expect(document.activeElement).toBe(link);
  } finally {
    failed.mockRestore();
  }
});

test("a focused Waiting row that its record takes out of State: Open hands the focus to the row left", async () => {
  const rootRead = commentBody as unknown as CommentRead;
  const resolved = {
    ...rootRead.comment,
    id: "late-comment",
    issue_key: ISSUE.key,
    resolved: true,
  };
  const gate = Promise.withResolvers<CommentRead>();
  const held = spyOn(api, "getComment").mockImplementation(() => gate.promise);
  try {
    const lateReply = {
      ...issueThreadRow(ISSUE, {
        kind: "comment",
        row: { comment: resolved, last_activity_at: "2026-11-26T12:30:00Z", replies: null },
      }),
      unread: true,
      unread_count: 1,
    };
    const client = seededClient({ replies: [unread("message", "healthy-message"), lateReply] });
    drawWaiting(client, "&state=open");
    focusedTitle("late-comment");

    await act(async () => gate.resolve({ ...rootRead, comment: resolved }));
    await waitFor(() =>
      expect(document.querySelector('[data-inbox-row="reply:late-comment"]')).toBeNull()
    );

    expect(document.activeElement).toBe(
      document.querySelector('[data-inbox-row="reply:healthy-message"]')
    );
  } finally {
    held.mockRestore();
  }
});

test("a focused last Waiting row that its record takes out of State: Open hands the focus to the list that now says it is empty", async () => {
  const rootRead = commentBody as unknown as CommentRead;
  const resolved = {
    ...rootRead.comment,
    id: "last-comment",
    issue_key: ISSUE.key,
    resolved: true,
  };
  const gate = Promise.withResolvers<CommentRead>();
  const held = spyOn(api, "getComment").mockImplementation(() => gate.promise);
  try {
    const lastReply = {
      ...issueThreadRow(ISSUE, {
        kind: "comment",
        row: { comment: resolved, last_activity_at: "2026-11-26T12:30:00Z", replies: null },
      }),
      unread: true,
      unread_count: 1,
    };
    const client = seededClient({ replies: [lastReply] });
    drawWaiting(client, "&state=open");
    focusedTitle("last-comment");

    await act(async () => gate.resolve({ ...rootRead, comment: resolved }));
    await waitFor(() =>
      expect(document.querySelector("[data-issue-threads-empty]")).not.toBeNull()
    );

    expect(document.activeElement).toBe(document.querySelector("[data-issue-threads-list]"));
    expect(
      document.activeElement?.contains(document.querySelector("[data-issue-threads-empty]"))
    ).toBe(true);
  } finally {
    held.mockRestore();
  }
});
