import { afterEach, expect, spyOn } from "bun:test";
import type { CommentThreadPage, CommentThreadRow, MessageThreadPage } from "@legion/contracts";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, renderHook, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HttpResponse, http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { appQueryClient } from "../../__tests__/app-query-client";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { expectNothingActsAtOnce } from "../../__tests__/kept-page";
import { answerRequests } from "../../__tests__/network";
import { test } from "../../__tests__/unmounting-test";
import { ApiError, api } from "../../api/client";
import {
  handoffQuery,
  handoffsQuery,
  inboxQuery,
  myRepliesOwnerQuery,
  whoAmIQuery,
} from "../../api/queries";
import type {
  AskRead,
  CommentRead,
  Handoff,
  HandoffSummary,
  MyReplyRow,
  MyReplyThreadRow,
} from "../../api/types";
import { dashboardRepliesQuery } from "../dashboard/unread-replies";
import askBody from "../issue-page/threads/fixtures/ask.json";
import commentBody from "../issue-page/threads/fixtures/comment-head.json";
import commentsBody from "../issue-page/threads/fixtures/comments-in.json";
import agentMessagesBody from "../issue-page/threads/fixtures/messages-none.json";
import { askQuery, commentQuery } from "../refs/reference-target";
import { issueThreadRow } from "./issue-thread-rows";
import ThreadsTab from "./ThreadsTab";
import {
  entryRecord,
  issueAskThreadsQuery,
  issueCommentThreadsQuery,
  issueMessageThreadsQuery,
  useIssueThread,
  useIssueThreads,
} from "./useIssueThreads";

const ISSUE = { key: "CORE-1", title: "Threads of one issue" };
const COMMENTS = (commentsBody as unknown as CommentThreadPage).threads ?? [];
const AGENT_MESSAGES = (agentMessagesBody as unknown as MessageThreadPage).threads ?? [];
const clients: QueryClient[] = [];
const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const client of clients) client.clear();
  clients.length = 0;
  onlineManager.setOnline(true);
  for (const stub of restores.splice(0)) stub.mockRestore();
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

function handoff(id: string, created_at: string, issue_key = ISSUE.key): HandoffSummary {
  return {
    author: { id: "e2e-implementer", kind: "session", origin: { session_title: "Implementer" } },
    created_at,
    id,
    issue_key,
    phase: "implement",
    version: 1,
  };
}

function seededClient(seed: {
  readonly asks?: readonly AskRead[];
  readonly comments?: CommentThreadPage["threads"];
  readonly handoffs?: readonly HandoffSummary[];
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
  client.setQueryData(
    issueMessageThreadsQuery(ISSUE.key, { person: "none" }).queryKey,
    page(AGENT_MESSAGES, false)
  );
  client.setQueryData(issueAskThreadsQuery(ISSUE.key).queryKey, page([], false));
  client.setQueryData(handoffsQuery(ISSUE.key).queryKey, [...(seed.handoffs ?? [])]);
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

function hookOf(section: "agents" | "all" | "waiting", client: QueryClient) {
  return renderHook(() => useIssueThreads(ISSUE, section, "alice"), within(client)).result;
}

function readThreads(
  section: "agents" | "all" | "waiting",
  seed: Parameters<typeof seededClient>[0]
) {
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

function unread(kind: "ask" | "comment" | "message", id: string): MyReplyThreadRow {
  return {
    issue: ISSUE,
    kind,
    priority_from: null,
    read_through: "2026-11-26T11:00:00Z",
    ref: `/issues/${ISSUE.key}/${kind}s/${id}`,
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
    expect(list.current.rows.map(entryRecord)).toEqual(["detail-ask", "healthy-message"]);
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
    expect(list.current.rows.map(entryRecord)).toEqual(["detail-ask", "healthy-message"]);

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

type ThreadsRead =
  | "ask root"
  | "asks"
  | "comment root"
  | "comments"
  | "handoffs"
  | "inbox"
  | "messages"
  | "unread";

const NO_THREADS = { before: null, remaining: 0, threads: [] };

const refused = () => new ApiError(404, { code: "SOURCE_NOT_FOUND", error: "test refusal" });

function commentThread(id: string, at: string): CommentThreadRow {
  const [recorded] = COMMENTS;
  if (recorded === undefined) throw new Error("the recorded page holds no comment thread");
  return {
    ...recorded,
    comment: { ...recorded.comment, id, issue_key: ISSUE.key },
    last_activity_at: at,
  };
}

function stubThreadsReads(failing: readonly ThreadsRead[], replies: readonly MyReplyRow[] = []) {
  const asked: Partial<Record<ThreadsRead, number>> = {};
  const second = Promise.withResolvers<void>();
  const third = new Map(failing.map((name) => [name, Promise.withResolvers<void>()] as const));
  async function read<T>(name: ThreadsRead, answer: T): Promise<T> {
    const attempt = (asked[name] ?? 0) + 1;
    asked[name] = attempt;
    const own = third.get(name);
    if (own === undefined) return answer;
    if (attempt === 1) throw refused();
    await (attempt === 2 ? second.promise : own.promise);
    return answer;
  }
  const root = commentBody as unknown as CommentRead;
  restores.push(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "getInbox").mockImplementation(() => read("inbox", [])),
    spyOn(api, "listMyReplies").mockImplementation(async ({ state }) => {
      const rows = state === "unread" ? [...replies] : [];
      const answer = {
        as_of: "2026-11-26T12:00:00Z",
        limit: 50,
        offset: 0,
        rows,
        total: rows.length,
      };
      return state === "unread" ? read("unread", answer) : answer;
    }),
    spyOn(api, "listCommentThreads").mockImplementation(() =>
      read("comments", {
        ...NO_THREADS,
        threads: [commentThread("only-comment", "2026-11-26T12:00:00Z")],
      })
    ),
    spyOn(api, "listMessageThreads").mockImplementation((_key, query) =>
      read(
        "messages",
        query?.person === "none" ? { ...NO_THREADS, threads: AGENT_MESSAGES } : NO_THREADS
      )
    ),
    spyOn(api, "listHandoffs").mockImplementation(() =>
      read("handoffs", [handoff("handoff-back", "2026-11-26T12:00:00Z")])
    ),
    spyOn(api, "listAskThreads").mockImplementation(() => read("asks", NO_THREADS)),
    spyOn(api, "getAsk").mockImplementation((id) => read("ask root", answered(id))),
    spyOn(api, "getComment").mockImplementation((id) =>
      read("comment root", { ...root, comment: { ...root.comment, id, issue_key: ISSUE.key } })
    )
  );
  return {
    answerThird: (name: ThreadsRead) => act(async () => third.get(name)?.resolve()),
    asked: () => ({ ...asked }),
    endSecond: (error?: ApiError) =>
      act(async () => (error === undefined ? second.resolve() : second.reject(error))),
  };
}

async function drawThreads(control: string, search = "") {
  const client = appQueryClient();
  clients.push(client);
  render(
    <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1${search}`]}>
      <QueryClientProvider client={client}>
        <main>
          <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
  await waitFor(() => {
    expect(screen.getByRole("button", { name: control })).toBeInTheDocument();
    expect(client.isFetching()).toBe(0);
  });
  return {
    client,
    control: screen.getByRole<HTMLButtonElement>("button", { name: control }),
    main: screen.getByRole("main"),
  };
}

function threadRowIds(): (string | undefined)[] {
  return [...document.querySelectorAll<HTMLElement>("[data-inbox-row]")].map(
    (row) => row.dataset.inboxRow
  );
}

function expectHeld(control: HTMLButtonElement, name: string, busy: string): void {
  expect(focusedName(control, name) ?? "nothing").toBe(name);
  expect(control.isConnected).toBe(true);
  expect(heldNotDisabled(control, name)).toBe(true);
  expect(control).toHaveTextContent(busy);
}

interface ThreadsRetry {
  readonly after: readonly string[];
  readonly during: readonly string[];
  readonly failing: readonly [ThreadsRead, ThreadsRead];
  readonly message: string;
  readonly name: string;
  readonly replies: readonly MyReplyRow[];
  readonly search: string;
}

const WAITING_ROWS = ["reply:detail-ask", "reply:healthy-message", "reply:detail-comment"];

const RETRIES: ThreadsRetry[] = [
  {
    after: ["reply:only-comment"],
    during: [],
    failing: ["comments", "messages"],
    message: "Couldn't load this issue's threads.",
    name: "All list",
    replies: [],
    search: "",
  },
  {
    after: ["reply:healthy-message"],
    during: [],
    failing: ["unread", "inbox"],
    message: "Couldn't load this issue's threads.",
    name: "Waiting on me list",
    replies: [unread("message", "healthy-message")],
    search: "&section=waiting",
  },
  {
    after: WAITING_ROWS,
    during: WAITING_ROWS,
    failing: ["ask root", "comment root"],
    message: "Couldn't load the state of some threads.",
    name: "Partial root state",
    replies: [...UNREAD, unread("comment", "detail-comment")],
    search: "&section=waiting",
  },
  {
    after: ["handoff:handoff-back", "reply:a92a5f53-93cf-41d1-adc0-76b5ad7eb56c"],
    during: [],
    failing: ["handoffs", "messages"],
    message: "Couldn't load this issue's threads.",
    name: "Agents list",
    replies: [],
    search: "&section=agents",
  },
];

test.each(RETRIES)(
  "$name Retry keeps focus through paused reads, refuses another press, survives another failure and lands after both failed reads answer",
  async ({ after, during, failing, message, replies, search }) => {
    const user = userEvent.setup();
    const [first, last] = failing;
    const reads = stubThreadsReads(failing, replies);
    const { control: retry, main } = await drawThreads("Retry", search);
    expect(screen.getByText(message)).toBeInTheDocument();
    expect(threadRowIds()).toEqual([...during]);
    const asked = reads.asked();
    expect([asked[first], asked[last]]).toEqual([1, 1]);

    act(() => onlineManager.setOnline(false));
    act(() => retry.focus());
    for (const _press of [1, 2]) {
      await user.keyboard("{Enter}");
      await afterFrameAndTasks();
      expectHeld(retry, "Retry", "Retrying…");
      expect(threadRowIds()).toEqual([...during]);
      expect(reads.asked()).toEqual(asked);
    }

    await act(async () => onlineManager.setOnline(true));
    await waitFor(() => expect(reads.asked()).toEqual({ ...asked, [first]: 2, [last]: 2 }));
    await user.keyboard("{Enter}");
    expectHeld(retry, "Retry", "Retrying…");
    await reads.endSecond(refused());
    await waitFor(() => expect(retry).toHaveTextContent(/^Retry$/u));
    await afterFrameAndTasks();
    expect(retry).toHaveFocus();
    expect(retry).not.toHaveAttribute("aria-disabled");
    expect(threadRowIds()).toEqual([...during]);
    expect(reads.asked()).toEqual({ ...asked, [first]: 2, [last]: 2 });

    await pressHeld(user, retry, { name: "Retry", sent: () => (reads.asked()[last] ?? 0) - 2 });
    await reads.answerThird(first);
    await afterFrameAndTasks();
    expectHeld(retry, "Retry", "Retrying…");
    expect(threadRowIds()).toEqual([...during]);
    await user.keyboard("{Enter}");
    expect(reads.asked()).toEqual({ ...asked, [first]: 3, [last]: 3 });

    await reads.answerThird(last);
    await waitFor(() => expect(retry.isConnected).toBe(false));
    await afterFrameAndTasks();
    expect(screen.queryByText(message)).toBeNull();
    expect(threadRowIds()).toEqual([...after]);
    expectNothingActsAtOnce();
    expect(main.contains(document.activeElement)).toBe(true);
    expect(reads.asked()).toEqual({ ...asked, [first]: 3, [last]: 3 });
  }
);

test.each(RETRIES)(
  "$name Retry leaves the focus where the reader moved it while its reads are out",
  async ({ after, failing, replies, search }) => {
    const user = userEvent.setup();
    const [first, last] = failing;
    const reads = stubThreadsReads(failing, replies);
    const { control: retry } = await drawThreads("Retry", search);
    const asked = reads.asked();
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(reads.asked()).toEqual({ ...asked, [first]: 2, [last]: 2 }));
    await afterFrameAndTasks();
    expectHeld(retry, "Retry", "Retrying…");

    await user.tab({ shift: true });
    const chosen = document.activeElement;
    expect(document.body).not.toHaveFocus();
    expect(retry).not.toHaveFocus();
    await reads.endSecond();
    await waitFor(() => expect(retry.isConnected).toBe(false));
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(chosen);
    expect(threadRowIds()).toEqual([...after]);
  }
);

test("the partial-state Retry reads its failed roots without retrying a failed refresh of the loaded list", async () => {
  const user = userEvent.setup();
  const reads = stubThreadsReads(
    ["ask root", "comment root"],
    [...UNREAD, unread("comment", "detail-comment")]
  );
  const { client, control: retry } = await drawThreads("Retry", "&section=waiting");
  const inbox = spyOn(api, "getInbox").mockRejectedValue(refused());
  restores.push(inbox);
  const before = inbox.mock.calls.length;
  await act(async () => {
    await client.refetchQueries({ exact: true, queryKey: inboxQuery().queryKey });
  });
  expect(inbox).toHaveBeenCalledTimes(before + 1);
  expect(screen.getByText("Couldn't load the state of some threads.")).toBeInTheDocument();
  act(() => retry.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => {
    expect(reads.asked()["ask root"]).toBe(2);
    expect(reads.asked()["comment root"]).toBe(2);
  });
  expectHeld(retry, "Retry", "Retrying…");
  expect(inbox).toHaveBeenCalledTimes(before + 1);
  await reads.endSecond();
  await waitFor(() => expect(retry.isConnected).toBe(false));
  expect(threadRowIds()).toEqual(WAITING_ROWS);
});

function stubLastPage() {
  stubThreadsReads([]);
  const last = Promise.withResolvers<CommentThreadPage>();
  const comments = spyOn(api, "listCommentThreads").mockImplementation(async (_key, query) =>
    query?.before === undefined
      ? {
          before: "2026-11-26T12:00:00.000000Z,00000000-0000-0000-0000-000000000001",
          remaining: 1,
          threads: [commentThread("newest-comment", "2026-11-26T12:00:00Z")],
        }
      : last.promise
  );
  restores.push(comments);
  return {
    answer: () =>
      act(async () =>
        last.resolve({
          ...NO_THREADS,
          threads: [commentThread("oldest-comment", "2026-11-26T11:00:00Z")],
        })
      ),
    sent: () => comments.mock.calls.filter(([, query]) => query?.before !== undefined).length,
  };
}

test("Show more threads keeps the focus while the last page is out, sends one read for two presses and hands the focus on as it goes", async () => {
  const user = userEvent.setup();
  const page = stubLastPage();
  const { control: more, main } = await drawThreads("Show more threads");
  await pressHeld(user, more, { name: "Show more threads", sent: page.sent });
  expect(more).toHaveTextContent("Loading more threads…");
  expect(threadRowIds()).toEqual(["reply:newest-comment"]);

  await page.answer();
  await waitFor(() => expect(more.isConnected).toBe(false));
  await afterFrameAndTasks();
  expect(threadRowIds()).toEqual(["reply:newest-comment", "reply:oldest-comment"]);
  expect(page.sent()).toBe(1);
  expect(document.body).not.toHaveFocus();
  expect(main.contains(document.activeElement)).toBe(true);
});

test("Show more threads is held while its read waits for the network, and reads once when the network is back", async () => {
  const user = userEvent.setup();
  const page = stubLastPage();
  const { control: more } = await drawThreads("Show more threads");
  act(() => onlineManager.setOnline(false));
  act(() => more.focus());
  for (const _press of [1, 2]) {
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expectHeld(more, "Show more threads", "Loading more threads…");
    expect(page.sent()).toBe(0);
  }

  await act(async () => onlineManager.setOnline(true));
  await waitFor(() => expect(page.sent()).toBe(1));
  await page.answer();
  await waitFor(() => expect(more.isConnected).toBe(false));
  expect(page.sent()).toBe(1);
});

const AGENT_ROW = "reply:a92a5f53-93cf-41d1-adc0-76b5ad7eb56c";

function agentRow(): Element {
  const row = document.querySelector(`[data-inbox-row="${AGENT_ROW}"]`);
  if (row === null) throw new Error("Agents draws no row of its recorded thread");
  return row;
}

test("the handoff Retry of Agents keeps the agent row and the focus while its read is out, sends one read for two presses, can be pressed after another failure, and leaves the focus on View once the handoffs arrive", async () => {
  const user = userEvent.setup();
  const message = "Couldn't load some of this issue's threads.";
  const reads = stubThreadsReads(["handoffs"]);
  const { control: retry } = await drawThreads("Retry", "&section=agents");
  expect(screen.queryAllByText(message)).toHaveLength(1);
  expect(threadRowIds()).toEqual([AGENT_ROW]);
  const row = agentRow();
  const asked = reads.asked();
  expect([asked.messages, asked.handoffs]).toEqual([1, 1]);

  act(() => onlineManager.setOnline(false));
  act(() => retry.focus());
  for (const _press of [1, 2]) {
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expectHeld(retry, "Retry", "Retrying…");
    expect(threadRowIds()).toEqual([AGENT_ROW]);
    expect(agentRow() === row).toBe(true);
    expect(reads.asked()).toEqual(asked);
  }

  await act(async () => onlineManager.setOnline(true));
  await waitFor(() => expect(reads.asked()).toEqual({ ...asked, handoffs: 2 }));
  await user.keyboard("{Enter}");
  expectHeld(retry, "Retry", "Retrying…");
  await reads.endSecond(refused());
  await waitFor(() => expect(retry.textContent).toBe("Retry"));
  await afterFrameAndTasks();
  expect(focusedName(retry, "Retry")).toBe("Retry");
  expect(retry.getAttribute("aria-disabled")).toBeNull();
  expect(screen.queryAllByText(message)).toHaveLength(1);
  expect(threadRowIds()).toEqual([AGENT_ROW]);
  expect(agentRow() === row).toBe(true);
  expect(reads.asked()).toEqual({ ...asked, handoffs: 2 });

  await pressHeld(user, retry, {
    name: "Retry",
    sent: () => (reads.asked().handoffs ?? 0) - 2,
  });
  expect(threadRowIds()).toEqual([AGENT_ROW]);
  expect(agentRow() === row).toBe(true);

  await reads.answerThird("handoffs");
  await waitFor(() => expect(retry.isConnected).toBe(false));
  await afterFrameAndTasks();
  expect(screen.queryAllByText(message)).toHaveLength(0);
  expect(threadRowIds()).toEqual(["handoff:handoff-back", AGENT_ROW]);
  expect(agentRow() === row).toBe(true);
  expect(focusedName(screen.getByRole("button", { name: "View" }), "View")).toBe("View");
  expectNothingActsAtOnce();
  expect(reads.asked()).toEqual({ ...asked, handoffs: 3 });
});

test("the Retry of both failed Agents reads keeps the focus as the threads answer before the handoffs, and leaves it on View once the handoffs arrive", async () => {
  const user = userEvent.setup();
  const whole = "Couldn't load this issue's threads.";
  const part = "Couldn't load some of this issue's threads.";
  const reads = stubThreadsReads(["messages", "handoffs"]);
  const { control: retry } = await drawThreads("Retry", "&section=agents");
  expect(screen.queryAllByText(whole)).toHaveLength(1);
  expect(threadRowIds()).toEqual([]);
  const asked = reads.asked();
  expect([asked.messages, asked.handoffs]).toEqual([1, 1]);

  act(() => retry.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(reads.asked()).toEqual({ ...asked, handoffs: 2, messages: 2 }));
  await afterFrameAndTasks();
  expectHeld(retry, "Retry", "Retrying…");
  expect(screen.queryAllByText(whole)).toHaveLength(1);
  await reads.endSecond(refused());
  await waitFor(() => expect(retry.textContent).toBe("Retry"));
  await afterFrameAndTasks();

  await pressHeld(user, retry, {
    name: "Retry",
    sent: () => (reads.asked().handoffs ?? 0) - 2,
  });
  expect(reads.asked()).toEqual({ ...asked, handoffs: 3, messages: 3 });
  await reads.answerThird("messages");
  await waitFor(() => expect(threadRowIds()).toEqual([AGENT_ROW]));
  await afterFrameAndTasks();
  const row = agentRow();
  expect(screen.queryAllByText(whole)).toHaveLength(0);
  expect(screen.queryAllByText(part)).toHaveLength(1);
  expectHeld(retry, "Retry", "Retrying…");
  expectNothingActsAtOnce();
  await user.keyboard("{Enter}");
  expect(reads.asked()).toEqual({ ...asked, handoffs: 3, messages: 3 });

  await reads.answerThird("handoffs");
  await waitFor(() => expect(retry.isConnected).toBe(false));
  await afterFrameAndTasks();
  expect(screen.queryAllByText(part)).toHaveLength(0);
  expect(threadRowIds()).toEqual(["handoff:handoff-back", AGENT_ROW]);
  expect(agentRow() === row).toBe(true);
  expect(focusedName(screen.getByRole("button", { name: "View" }), "View")).toBe("View");
  expectNothingActsAtOnce();
  expect(reads.asked()).toEqual({ ...asked, handoffs: 3, messages: 3 });
});

test("Agents holds the issue's handoffs among its agent threads by the time each was written, and All holds none", () => {
  const message = AGENT_MESSAGES[0];
  if (message === undefined) throw new Error("the recorded page holds no agent thread");
  const handoffs = [
    handoff("handoff-before", "2026-11-26T11:00:00Z"),
    handoff("handoff-after", "2026-11-26T12:00:00Z"),
  ];

  const agents = readThreads("agents", { handoffs });
  const all = readThreads("all", { handoffs });

  expect(agents.pending).toBe(false);
  expect(agents.rows.map(entryRecord)).toEqual([
    "handoff-after",
    message.message.id,
    "handoff-before",
  ]);
  expect(all.rows.filter((entry) => entry.row.kind === "handoff")).toEqual([]);
});

test("Agents keeps its agent threads when its handoff read fails, says so in one line above them, and Retry draws the handoffs", async () => {
  const lost = spyOn(api, "listHandoffs").mockRejectedValue(
    new ApiError(503, { error: "unavailable" })
  );
  try {
    const client = seededClient({});
    client.removeQueries({ queryKey: handoffsQuery(ISSUE.key).queryKey });
    const list = hookOf("agents", client);
    await waitFor(() => expect(list.current.partFailed).toBe(true));
    expect([list.current.pending, list.current.error]).toEqual([false, false]);
    expect(list.current.rows.map(entryRecord)).toEqual(
      AGENT_MESSAGES.map((thread) => thread.message.id)
    );

    render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1&section=agents`]}>
        <QueryClientProvider client={client}>
          <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    expect(await screen.findByText("Couldn't load some of this issue's threads.")).toBeTruthy();
    expect(screen.queryByText("Couldn't load this issue's threads.")).toBeNull();
    const drawn = () =>
      [...document.querySelectorAll("[data-issue-threads-list] [data-inbox-row]")].map((row) =>
        row.getAttribute("data-inbox-row")
      );
    expect(drawn()).toHaveLength(AGENT_MESSAGES.length);

    lost.mockResolvedValue([handoff("handoff-back", "2026-11-26T12:00:00Z")]);
    act(() => screen.getByRole("button", { name: "Retry" }).click());
    await waitFor(() => expect(drawn()).toContain("handoff:handoff-back"));
    expect(screen.queryByText("Couldn't load some of this issue's threads.")).toBeNull();
  } finally {
    lost.mockRestore();
  }
});

test("the tab counts a handoff as Closed: State Closed lists it and State Open leaves it out", async () => {
  const client = seededClient({ handoffs: [handoff("handoff-done", "2026-11-26T12:00:00Z")] });
  const drawnAt = async (state: string) => {
    const view = render(
      <MemoryRouter
        initialEntries={[`/issues/${ISSUE.key}/threads?threads=1&section=agents&state=${state}`]}
      >
        <QueryClientProvider client={client}>
          <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    await screen.findByRole("list", { name: "Threads" });
    const rows = [...document.querySelectorAll("[data-issue-threads-list] [data-inbox-row]")].map(
      (row) => row.getAttribute("data-inbox-row")
    );
    view.unmount();
    return rows;
  };

  expect(await drawnAt("closed")).toContain("handoff:handoff-done");
  expect(await drawnAt("open")).not.toContain("handoff:handoff-done");
});

test("a handoff's address opens it from the list, or from its own record when the list does not hold it, and another issue's handoff says where it is", () => {
  const listed = handoff("handoff-listed", "2026-11-26T12:00:00Z");
  const own = handoff("handoff-own", "2026-11-26T11:00:00Z");
  const other = handoff("handoff-other", "2026-11-26T10:00:00Z", "CORE-2");
  const absent = () => HttpResponse.json({ error: "not found" }, { status: 404 });
  answerRequests(
    http.get("/api/v1/asks/:id", absent),
    http.get("/api/v1/comments/:id", absent),
    http.get("/api/v1/issues/:key/messages/:id", absent)
  );
  const client = seededClient({});
  for (const one of [own, other]) {
    const read: Handoff = { ...one, body: "{}", field_trees: {} };
    client.setQueryData(handoffQuery(one.id).queryKey, read);
  }
  const open = (
    id: string,
    entry?: { readonly row: { handoff: HandoffSummary; kind: "handoff" } }
  ) => renderHook(() => useIssueThread(ISSUE, id, entry), within(client)).result.current;

  expect(open(listed.id, { row: { handoff: listed, kind: "handoff" } })).toEqual({
    handoff: listed,
    kind: "handoff",
  });
  expect(open(own.id)).toMatchObject({ handoff: { id: own.id }, kind: "handoff" });
  expect(open(other.id)).toEqual({ issueKey: "CORE-2", kind: "elsewhere", thread: other.id });
});
