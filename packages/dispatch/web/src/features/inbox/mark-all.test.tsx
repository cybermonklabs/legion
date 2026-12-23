import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { realClock, settle } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerInboxReads, answerInboxReadsByType } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import {
  inboxThreadsQuery,
  myInboxCountQuery,
  myInboxKey,
  myRepliesKey,
  whoAmIQuery,
} from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import type { DispatchEvent, MyRepliesResponse, MyReplyRow } from "../../api/types";
import { ControlRow } from "../../components/ControlRow";
import { dangerText } from "../../theme/shell-classes";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { stoppedWriteNote } from "../writes/keyed-write";
import type { InboxFilters } from "./grouping";
import type { InboxListRow } from "./list-row";
import {
  MARK_ALL_REFUSED_TEXT,
  MARK_ALL_STOPPED_TEXT,
  markAllReadBody,
  marksThread,
  useMarkAllRead,
} from "./mark-all";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

const AS_OF = "2026-10-12T02:00:00Z";

function threadsRead(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return { as_of: AS_OF, limit: 0, offset: 0, rows: [...rows], total: rows.length };
}

function repliesAnswer(
  page: { readonly limit?: number },
  rows: readonly MyReplyRow[]
): MyRepliesResponse {
  if (page.limit !== 1) return threadsRead(rows);
  return { ...threadsRead([]), limit: 1, total: rows.filter((row) => row.unread).length };
}

function Bar({ filters = {} }: { filters?: InboxFilters }): ReactNode {
  const read = useQuery(inboxThreadsQuery());
  const rows: readonly InboxListRow[] = (read.data?.rows ?? []).map((thread) => ({
    kind: "thread",
    thread,
  }));
  const markAll = useMarkAllRead({ asOf: AS_OF, filters, rows });
  const count = useQuery(myInboxCountQuery()).data?.threads_unread;
  return (
    <>
      <output data-testid="inbox-count">{count}</output>
      <output data-testid="listed">{rows.length}</output>
      <output data-testid="unread">{(read.data?.rows ?? []).filter((t) => t.unread).length}</output>
      <ControlRow
        actions={
          markAll.offered
            ? [{ icon: null, label: "Mark all read", more: true, onPress: markAll.markAll }]
            : []
        }
      />
      {markAll.failure === "refused" ? (
        <p className={dangerText} data-inbox-mark-all-refused="" role="alert">
          {MARK_ALL_REFUSED_TEXT}
        </p>
      ) : markAll.failure === "stopped" ? (
        <p className={dangerText} data-inbox-mark-all-stopped="" role="alert">
          {MARK_ALL_STOPPED_TEXT}
        </p>
      ) : null}
    </>
  );
}

const CLIENT_OPTIONS = {
  defaultOptions: {
    mutations: { retry: false },
    queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
  },
};

function renderBar(
  rows: readonly MyReplyRow[],
  count: number,
  filters?: InboxFilters,
  client: QueryClient = new QueryClient(CLIENT_OPTIONS)
) {
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(inboxThreadsQuery().queryKey, threadsRead(rows));
  client.setQueryData(myInboxCountQuery().queryKey, {
    asks_waiting: 0,
    by_type: {},
    needs_you: count,
    threads_unread: count,
  });
  const tree = (narrowed: InboxFilters | undefined): ReactNode => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <main>
          <Bar filters={narrowed} />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(filters));
  return { client, narrow: (narrowed: InboxFilters) => view.rerender(tree(narrowed)) };
}

function inboxCount(): string {
  return screen.getByTestId("inbox-count").textContent ?? "";
}

function listed(): string {
  return screen.getByTestId("listed").textContent ?? "";
}

function unread(): string {
  return screen.getByTestId("unread").textContent ?? "";
}

test("the body carries the list's read mark and the filters the list is under", () => {
  expect(markAllReadBody({}, AS_OF)).toEqual({ kind: ["reply", "agent"], read_through: AS_OF });
  expect(
    markAllReadBody(
      { priority: ["P0", "none"], project: ["CORE"], type: ["comment"], urgency: ["none"] },
      AS_OF
    )
  ).toEqual({
    priority: ["P0", "none"],
    project: ["CORE"],
    read_through: AS_OF,
    type: ["comment"],
    urgency: ["none"],
  });
});

test("a thread written in since the read mark, or already read, is not one this press marks", () => {
  const body = markAllReadBody({}, AS_OF);
  const row = replyRow("c1");
  expect(marksThread(row, body)).toBe(true);
  expect(
    marksThread({ ...row, reply: { ...row.reply, created_at: "2026-10-12T03:00:00Z" } }, body)
  ).toBe(false);
  expect(marksThread({ ...row, unread: false }, body)).toBe(false);
  expect(marksThread(plannerAgentRow(), markAllReadBody({ project: ["CORE"] }, AS_OF))).toBe(false);
  expect(marksThread(plannerAgentRow(), markAllReadBody({ project: ["none"] }, AS_OF))).toBe(true);
});

test("More holds Mark all read only while the list holds an unread Reply or Agent row", async () => {
  const user = userEvent.setup();
  renderBar([replyRow("c1", { unread: false })], 0);
  expect(screen.queryByRole("button", { name: "More" })).not.toBeInTheDocument();
  cleanup();
  renderBar([replyRow("c1")], 1);
  expect(screen.queryByRole("button", { name: "Mark all read" })).not.toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "More" }));
  expect(screen.getByRole("menuitem", { name: "Mark all read" })).toBeTruthy();
});

async function markAllFromMore(user: UserEvent): Promise<void> {
  await user.click(screen.getByRole("button", { name: "More" }));
  await user.click(screen.getByRole("menuitem", { name: "Mark all read" }));
}

test("one press zeroes the count and draws the rows read, without taking one out of the list", async () => {
  const user = userEvent.setup();
  const marked = answerInboxReads();
  const settle = Promise.withResolvers<{ marked: number }>();
  marked.mockReturnValue(settle.promise);
  renderBar([replyRow("c1", { priority: 1 }), replyRow("c2", { priority: 1 })], 2, {
    priority: ["P1"],
  });

  expect(inboxCount()).toBe("2");
  await markAllFromMore(user);

  await waitFor(() => expect(unread()).toBe("0"));
  expect(listed()).toBe("2");
  expect(inboxCount()).toBe("0");
  expect(screen.queryByRole("button", { name: "More" })).not.toBeInTheDocument();
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();

  expect(marked.mock.calls[0]?.[0]).toEqual({
    kind: ["reply", "agent"],
    priority: ["P1"],
    read_through: AS_OF,
  });
  settle.resolve({ marked: 2 });
  await waitFor(() => expect(marked).toHaveBeenCalledTimes(1));
});

test("Mark all read hands the focus on at its press", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ marked: number }>();
  const mark = answerInboxReads().mockReturnValue(answer.promise);
  const row = replyRow("c1");
  const replies = spyOn(api, "listMyReplies").mockResolvedValue(
    threadsRead([{ ...row, unread: false }])
  );
  const stopFixup = emulateChromiumFocusFixup();
  renderBar([row], 1);
  try {
    const more = screen.getByRole("button", { name: "More" });
    act(() => more.focus());
    await user.keyboard("{Enter}");
    const item = screen.getByRole("menuitem", { name: "Mark all read" });
    // More's own opening press has ended by the item's press, a frame and a task later.
    await afterFrameAndTasks();
    act(() => item.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(mark).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    // More goes with its last action, and this bar draws no control before it, so the focus goes
    // to the main content's own stop (`ControlRow`), not to the page's body.
    expect(more).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("main"));
  } finally {
    await act(async () => answer.resolve({ marked: 1 }));
    cleanup();
    stopFixup();
    replies.mockRestore();
  }
});

test("a refused press brings the rows and the counts back and says nothing was marked", async () => {
  const user = userEvent.setup();
  const marked = answerInboxReads();
  marked.mockRejectedValue(new ApiError(404, { error: "not found" }));
  renderBar([replyRow("c1"), replyRow("c2")], 2);

  await markAllFromMore(user);

  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toBe(MARK_ALL_REFUSED_TEXT);
  expect(MARK_ALL_REFUSED_TEXT).toBe("Nothing was marked read.");
  expect(inboxCount()).toBe("2");
  expect(unread()).toBe("2");
  expect(listed()).toBe("2");
});

test("a press under Comment and Message marks by type, and an old server's 404 refuses it", async () => {
  const user = userEvent.setup();
  const byKind = answerInboxReads();
  const byType = answerInboxReadsByType();
  const settle = Promise.withResolvers<{ marked: number }>();
  byType.mockReturnValueOnce(settle.promise);
  const rows = [
    replyRow("c1", { kind: "comment" }),
    replyRow("m1", { kind: "message" }),
    replyRow("q1", { ask_type: "question", kind: "ask" }),
  ];
  const { client } = renderBar(rows, 3, { type: ["comment", "message"] });

  await markAllFromMore(user);
  await waitFor(() => expect(byType).toHaveBeenCalledTimes(1));
  expect(byType.mock.calls[0]?.[0]).toEqual({ read_through: AS_OF, type: ["comment", "message"] });
  expect(byKind).not.toHaveBeenCalled();
  await waitFor(() => expect(unread()).toBe("1"));
  expect(inboxCount()).toBe("1");
  settle.resolve({ marked: 2 });
  await waitFor(() => expect(client.isMutating()).toBe(0));

  cleanup();
  byType.mockRejectedValue(
    new ApiError(404, {
      code: "NOT_FOUND",
      error: "no route for POST /api/v1/me/inbox/read-by-type",
    })
  );
  renderBar(rows, 3, { type: ["question"] });
  await markAllFromMore(user);
  expect((await screen.findByRole("alert")).textContent).toBe(MARK_ALL_REFUSED_TEXT);
  expect(byType.mock.calls.at(-1)?.[0]).toEqual({ read_through: AS_OF, type: ["question"] });
  expect(byKind).not.toHaveBeenCalled();
  expect(unread()).toBe("3");
});

test("a read of the list asked before Mark all read does not put back the rows the press drew read", async () => {
  const user = userEvent.setup();
  const marked = answerInboxReads();
  const settle = Promise.withResolvers<{ marked: number }>();
  marked.mockReturnValue(settle.promise);
  const before = [replyRow("c1"), replyRow("c2")];
  const after = [replyRow("c1", { unread: false }), replyRow("c2", { unread: false })];
  const asked = Promise.withResolvers<MyRepliesResponse>();
  const listMyReplies = spyOn(api, "listMyReplies")
    .mockImplementationOnce(() => asked.promise)
    .mockImplementation(async (page) => repliesAnswer(page, after));
  // The one read answers its threads from the Inbox list read (`state: "inbox"`) and its counts
  // from a one-row page in this suite (`__tests__/network.ts`): the list reads are those.
  const listReads = () =>
    listMyReplies.mock.calls.filter(([page]) => page.state === "inbox").length;
  try {
    const { client } = renderBar(before, 2, undefined, new DispatchQueryClient(CLIENT_OPTIONS));
    let read = Promise.resolve();
    await act(async () => {
      read = client.refetchQueries({ queryKey: inboxThreadsQuery().queryKey });
    });
    expect(listReads()).toBe(1);

    await markAllFromMore(user);
    await waitFor(() => expect(unread()).toBe("0"));
    await act(async () => {
      asked.resolve(threadsRead(before));
    });
    expect(unread()).toBe("0");
    expect(listed()).toBe("2");
    expect(listReads()).toBe(1);

    await act(async () => {
      settle.resolve({ marked: 2 });
      await read;
    });
    await waitFor(() => expect(listReads()).toBe(3));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(unread()).toBe("0");
    expect(inboxCount()).toBe("0");
  } finally {
    listMyReplies.mockRestore();
  }
});

test("a read of the unread count asked before Mark all read does not put back the count the press zeroed", async () => {
  const user = userEvent.setup();
  const marked = answerInboxReads();
  const settle = Promise.withResolvers<{ marked: number }>();
  marked.mockReturnValue(settle.promise);
  const before = [replyRow("c1"), replyRow("c2")];
  const after = [replyRow("c1", { unread: false }), replyRow("c2", { unread: false })];
  const asked = Promise.withResolvers<MyRepliesResponse>();
  const listMyReplies = spyOn(api, "listMyReplies")
    .mockImplementationOnce(() => asked.promise)
    .mockImplementation(async (page) => repliesAnswer(page, after));
  try {
    const { client } = renderBar(before, 2, undefined, new DispatchQueryClient(CLIENT_OPTIONS));
    let read = Promise.resolve();
    await act(async () => {
      read = client.refetchQueries({ queryKey: myInboxCountQuery().queryKey });
    });
    expect(listMyReplies).toHaveBeenCalledTimes(1);

    await markAllFromMore(user);
    await waitFor(() => expect(inboxCount()).toBe("0"));
    await act(async () => {
      asked.resolve(repliesAnswer({ limit: 1 }, before));
    });
    expect(inboxCount()).toBe("0");
    expect(listMyReplies).toHaveBeenCalledTimes(1);

    await act(async () => {
      settle.resolve({ marked: 2 });
      await read;
    });
    await waitFor(() => expect(listMyReplies).toHaveBeenCalledTimes(4));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(inboxCount()).toBe("0");
    expect(unread()).toBe("0");
  } finally {
    listMyReplies.mockRestore();
  }
});

test("a read of the list or the count asked while Mark all read is out waits for its answer", async () => {
  const user = userEvent.setup();
  const marked = answerInboxReads();
  const settle = Promise.withResolvers<{ marked: number }>();
  marked.mockReturnValue(settle.promise);
  const before = [replyRow("c1"), replyRow("c2")];
  const after = [
    replyRow("c1", { unread: false }),
    replyRow("c2", { unread: false }),
    replyRow("c3"),
  ];
  let served = before;
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (page) =>
    repliesAnswer(page, served)
  );
  try {
    const { client } = renderBar(before, 2, undefined, new DispatchQueryClient(CLIENT_OPTIONS));
    await markAllFromMore(user);
    await waitFor(() => expect(unread()).toBe("0"));
    expect(inboxCount()).toBe("0");

    await act(async () => {
      void client.invalidateQueries({ queryKey: myRepliesKey });
      void client.invalidateQueries({ queryKey: myInboxKey });
    });
    expect(listMyReplies).not.toHaveBeenCalled();
    expect(client.getQueryState(inboxThreadsQuery().queryKey)?.fetchStatus).toBe("fetching");
    expect(client.getQueryState(myInboxCountQuery().queryKey)?.fetchStatus).toBe("fetching");
    expect(unread()).toBe("0");
    expect(inboxCount()).toBe("0");

    served = after;
    await act(async () => {
      settle.resolve({ marked: 2 });
    });
    await waitFor(() => expect(listed()).toBe("3"));
    expect(listMyReplies).toHaveBeenCalled();
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(unread()).toBe("1");
    expect(inboxCount()).toBe("1");
  } finally {
    listMyReplies.mockRestore();
  }
});

function threadStateEvent(payload: { login: string; thread_id?: string }): DispatchEvent {
  return {
    actor: { id: payload.login, kind: "user" },
    created_at: "2026-10-12T02:01:00Z",
    id: 1,
    issue_key: null,
    notify: false,
    payload,
    seq: 1,
    type: "user_thread_state.updated",
  } as DispatchEvent;
}

function agentStateEvent(payload: { login: string; session_id: string }): DispatchEvent {
  return {
    actor: { id: payload.login, kind: "user" },
    created_at: "2026-10-12T02:01:00Z",
    id: 1,
    issue_key: null,
    notify: false,
    payload,
    seq: 1,
    type: "user_agent_state.updated",
  } as DispatchEvent;
}

test("a reply thread somebody else starts while Mark all read is out shows once the press's thread-state event has come", async () => {
  const user = userEvent.setup();
  const marked = answerInboxReads();
  const settled = Promise.withResolvers<{ marked: number }>();
  marked.mockReturnValue(settled.promise);
  const before = [replyRow("c1"), replyRow("c2")];
  let served = before;
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (page) =>
    repliesAnswer(page, served)
  );
  try {
    const { client } = renderBar(before, 2, undefined, new DispatchQueryClient(CLIENT_OPTIONS));
    await markAllFromMore(user);
    await waitFor(() => expect(unread()).toBe("0"));
    expect(inboxCount()).toBe("0");

    const started = replyRow("c3");
    served = [
      replyRow("c1", { unread: false }),
      replyRow("c2", { unread: false }),
      { ...started, reply: { ...started.reply, author: { id: "bob", kind: "user" } } },
    ];
    await act(async () => {
      hearLiveEvent(client, threadStateEvent({ login: "alice", thread_id: "c1" }), "alice");
      hearLiveEvent(client, threadStateEvent({ login: "bob" }), "alice");
      hearLiveEvent(client, agentStateEvent({ login: "alice", session_id: "planner" }), "alice");
      void client.invalidateQueries({ queryKey: myRepliesKey });
      void client.invalidateQueries({ queryKey: myInboxKey });
      await settle();
    });
    expect(listMyReplies).not.toHaveBeenCalled();
    expect(client.getQueryState(inboxThreadsQuery().queryKey)?.fetchStatus).toBe("fetching");
    expect(client.getQueryState(myInboxCountQuery().queryKey)?.fetchStatus).toBe("fetching");
    expect(listed()).toBe("2");

    await act(async () => {
      hearLiveEvent(client, threadStateEvent({ login: "alice" }), "alice");
      void client.invalidateQueries({ queryKey: myRepliesKey });
      void client.invalidateQueries({ queryKey: myInboxKey });
    });
    await waitFor(() => expect(listed()).toBe("3"));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(listMyReplies).toHaveBeenCalled();
    expect(client.isMutating()).toBe(1);
    expect(unread()).toBe("1");
    expect(inboxCount()).toBe("1");

    await act(async () => {
      settled.resolve({ marked: 2 });
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await waitFor(() => expect(client.isFetching()).toBe(0));
  } finally {
    listMyReplies.mockRestore();
  }
});

test("a refused press's word goes once the reader narrows the list another way", async () => {
  const user = userEvent.setup();
  answerInboxReads().mockRejectedValue(new ApiError(404, { error: "not found" }));
  const bar = renderBar([replyRow("c1", { priority: 1 }), replyRow("c2")], 2);

  await markAllFromMore(user);
  expect((await screen.findByRole("alert")).textContent).toBe(MARK_ALL_REFUSED_TEXT);

  bar.narrow({ priority: ["P1"] });
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "More" }));
  expect(screen.getByRole("menuitem", { name: "Mark all read" })).toBeTruthy();
  bar.narrow({});
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
});

test("a stopped press reads the list again rather than saying nothing was marked", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  answerInboxReads().mockRejectedValue(
    new NetworkError("/api/v1/me/inbox/read", new TypeError("Failed to fetch"))
  );
  const reread = spyOn(api, "listMyReplies").mockImplementation(async (page) =>
    page.limit === 1
      ? threadsRead([])
      : threadsRead([replyRow("c1", { unread: false }), replyRow("c2", { unread: false })])
  );
  const { client } = renderBar([replyRow("c1"), replyRow("c2")], 2);
  try {
    await markAllFromMore(user);
    await stopTheLateWrite(client);

    expect(screen.getByRole("alert").textContent).toBe(
      stoppedWriteNote("the read mark", "saved", {
        anew: "The Inbox is read again from Dispatch, and Mark all read sends a new mark for any thread still unread.",
      })
    );
    expect(reread).toHaveBeenCalled();
    expect(unread()).toBe("0");
    expect(inboxCount()).toBe("0");
    expect(listed()).toBe("2");
  } finally {
    reread.mockRestore();
    realClock();
  }
});
