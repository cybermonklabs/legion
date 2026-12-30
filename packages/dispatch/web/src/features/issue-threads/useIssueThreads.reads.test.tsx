import { afterEach, expect, jest, spyOn } from "bun:test";
import type { CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  cleanup,
  within as inside,
  render,
  renderHook,
  screen,
  waitFor,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HttpResponse, http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { appQueryClient } from "../../__tests__/app-query-client";
import { jump, realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import {
  dwellOn,
  type IntersectionControl,
  installIntersectionObserver,
} from "../../__tests__/intersection-observer";
import { expectNothingActsAtOnce } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { answerIssueStates } from "../../__tests__/send-answers";
import { test } from "../../__tests__/unmounting-test";
import { ApiError, api } from "../../api/client";
import {
  handoffQuery,
  handoffsQuery,
  inboxQuery,
  myRepliesOwnerQuery,
  userStateQuery,
  whoAmIQuery,
} from "../../api/queries";
import type {
  AskRead,
  CommentRead,
  DispatchEvent,
  Handoff,
  HandoffSummary,
  MyReplyRow,
  MyReplyThreadRow,
  UserIssueState,
} from "../../api/types";
import { readOut } from "../../components/read-button";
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
const CURSOR = "2026-11-26T11:38:06.000000Z,00000000-0000-0000-0000-000000000001";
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

function page<T>(threads: readonly T[], more: boolean, at = CURSOR) {
  return {
    pageParams: [null],
    pages: [
      {
        before: more ? at : null,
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
  client.setQueryData(userStateQuery().queryKey, {});
  client.setQueryData(["events", ISSUE.key, "head"], []);
  client.setQueryData(["events", ISSUE.key, "unread-boundary", 0], []);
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
  act(() => link.focus());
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
        threads: [commentThread("only-comment", 0)],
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

async function drawThreadsWith(control: string, search = "") {
  const client = appQueryClient();
  clients.push(client);
  restores.push(
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getIssueEvents").mockResolvedValue([])
  );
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
  readonly half: readonly string[];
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
    half: ["reply:only-comment"],
    message: "Couldn't load some of this issue's threads.",
    name: "All list",
    replies: [],
    search: "",
  },
  {
    after: ["reply:healthy-message"],
    during: [],
    failing: ["unread", "inbox"],
    half: [],
    message: "Couldn't load this issue's threads.",
    name: "Waiting on me list",
    replies: [unread("message", "healthy-message")],
    search: "&section=waiting",
  },
  {
    after: WAITING_ROWS,
    during: WAITING_ROWS,
    failing: ["ask root", "comment root"],
    half: WAITING_ROWS,
    message: "Couldn't load the state of some threads.",
    name: "Partial root state",
    replies: [...UNREAD, unread("comment", "detail-comment")],
    search: "&section=waiting",
  },
  {
    after: ["handoff:handoff-back", "reply:a92a5f53-93cf-41d1-adc0-76b5ad7eb56c"],
    during: [],
    failing: ["handoffs", "messages"],
    half: ["handoff:handoff-back"],
    message: "Couldn't load this issue's threads.",
    name: "Agents list",
    replies: [],
    search: "&section=agents",
  },
];

test.each(RETRIES)(
  "$name Retry keeps focus through paused reads, refuses another press, survives another failure and lands after both failed reads answer",
  async ({ after, during, failing, half, message, replies, search }) => {
    const user = userEvent.setup();
    const [first, last] = failing;
    const reads = stubThreadsReads(failing, replies);
    const { control: retry, main } = await drawThreadsWith("Retry", search);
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
    expect(threadRowIds()).toEqual([...half]);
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
    const { control: retry } = await drawThreadsWith("Retry", search);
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

test("All says that the whole list failed while all three of its reads have failed, and its Retry keeps the focus as one read answers and the line comes to name a part", async () => {
  const user = userEvent.setup();
  const whole = "Couldn't load this issue's threads.";
  const part = "Couldn't load some of this issue's threads.";
  const reads = stubThreadsReads(["comments", "messages", "asks"]);
  const { control: retry, main } = await drawThreadsWith("Retry");
  const lines = () => [whole, part].filter((line) => screen.queryByText(line) !== null);
  expect(lines()).toEqual([whole]);
  expect(threadRowIds()).toEqual([]);

  act(() => retry.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(reads.asked()).toMatchObject({ asks: 2, comments: 2, messages: 2 }));
  await afterFrameAndTasks();
  expectHeld(retry, "Retry", "Retrying…");
  expect(lines()).toEqual([whole]);
  await reads.endSecond(refused());
  await waitFor(() => expect(retry.textContent).toBe("Retry"));
  await afterFrameAndTasks();
  expect(lines()).toEqual([whole]);

  await pressHeld(user, retry, { name: "Retry", sent: () => (reads.asked().asks ?? 0) - 2 });
  await reads.answerThird("comments");
  await waitFor(() => expect(threadRowIds()).toEqual(["reply:only-comment"]));
  await afterFrameAndTasks();
  expect(lines()).toEqual([part]);
  expectHeld(retry, "Retry", "Retrying…");

  await reads.answerThird("messages");
  await reads.answerThird("asks");
  await waitFor(() => expect(retry.isConnected).toBe(false));
  await afterFrameAndTasks();
  expect(lines()).toEqual([]);
  expect(threadRowIds()).toEqual(["reply:only-comment"]);
  expect(main.contains(document.activeElement)).toBe(true);
  expect(reads.asked()).toMatchObject({ asks: 3, comments: 3, messages: 3 });
});

test("the partial-state Retry reads its failed roots without retrying a failed refresh of the loaded list", async () => {
  const user = userEvent.setup();
  const reads = stubThreadsReads(
    ["ask root", "comment root"],
    [...UNREAD, unread("comment", "detail-comment")]
  );
  const { client, control: retry } = await drawThreadsWith("Retry", "&section=waiting");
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
          threads: [commentThread("newest-comment", 0)],
        }
      : last.promise
  );
  restores.push(comments);
  return {
    answer: () =>
      act(async () =>
        last.resolve({
          ...NO_THREADS,
          threads: [commentThread("oldest-comment", -60)],
        })
      ),
    sent: () => comments.mock.calls.filter(([, query]) => query?.before !== undefined).length,
  };
}

test("Show more threads keeps the focus while the last page is out, sends one read for two presses and hands the focus on as it goes", async () => {
  const user = userEvent.setup();
  const page = stubLastPage();
  const { control: more, main } = await drawThreadsWith("Show more threads");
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
  const { control: more } = await drawThreadsWith("Show more threads");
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
  const { control: retry } = await drawThreadsWith("Retry", "&section=agents");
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
  const { control: retry } = await drawThreadsWith("Retry", "&section=agents");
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

test("at column width, Escape from New thread's composer gives the focus back to New thread", async () => {
  const width = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return this.hasAttribute("data-issue-threads") ? 1_440 : (width?.get?.call(this) ?? 0);
    },
  });
  try {
    drawThreads(seededClient({ comments: [commentThread("c-5", 5)] }));
    await waitFor(() =>
      expect(document.querySelector('[data-issue-threads="columns"]')).not.toBeNull()
    );
    const opener = screen.getByRole("button", { name: "New thread" });
    act(() => {
      opener.focus();
      opener.click();
    });
    const box = await screen.findByRole("textbox", { name: "Comment" });
    await waitFor(() => expect(document.activeElement).toBe(box));
    act(() => {
      box.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Escape" })
      );
    });
    await waitFor(() => expect(document.querySelector("[data-issue-threads-new]")).toBeNull());
    expect(document.activeElement).toBe(opener);
  } finally {
    if (width !== undefined) Object.defineProperty(HTMLElement.prototype, "clientWidth", width);
  }
});

test("Escape from New thread's composer gives the focus to the New thread drawn now, after a narrow and wide again width drew it anew", async () => {
  const sizes = installResizeObserver();
  try {
    drawThreads(seededClient({ comments: [commentThread("c-5", 5)] }));
    const tab = document.querySelector<HTMLElement>("[data-issue-threads]");
    if (tab === null) throw new Error("the Threads tab is not drawn");
    let width = 1_440;
    Object.defineProperty(tab, "clientWidth", { configurable: true, get: () => width });
    act(() => sizes.resize(tab));
    expect(tab.dataset.issueThreads).toBe("columns");
    const first = screen.getByRole("button", { name: "New thread" });
    act(() => {
      first.focus();
      first.click();
    });
    const box = await screen.findByRole("textbox", { name: "Comment" });
    await waitFor(() => expect(document.activeElement).toBe(box));

    width = 700;
    act(() => sizes.resize(tab));
    expect(tab.dataset.issueThreads).toBe("single");
    await waitFor(() => expect(first.isConnected).toBe(false));
    width = 1_440;
    act(() => sizes.resize(tab));
    const drawn = screen.getByRole("button", { name: "New thread" });
    expect(drawn, "the wide width drew New thread anew").not.toBe(first);

    const boxNow = await screen.findByRole("textbox", { name: "Comment" });
    act(() => boxNow.focus());
    act(() => {
      boxNow.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Escape" })
      );
    });
    await waitFor(() => expect(document.querySelector("[data-issue-threads-new]")).toBeNull());
    expect(document.activeElement).toBe(drawn);
  } finally {
    sizes.restore();
  }
});

function commentThread(id: string, minute: number) {
  const first = COMMENTS[0];
  if (first === undefined) throw new Error("the recorded page holds no comment thread");
  return {
    ...first,
    comment: { ...first.comment, author: { id: "alice", kind: "user" as const }, id },
    last_activity_at: new Date(Date.UTC(2026, 10, 26, 12, minute)).toISOString(),
  };
}

function positionOf(id: string, minute: number): string {
  return `${new Date(Date.UTC(2026, 10, 26, 12, minute)).toISOString()},${id}`;
}

function absent(): ApiError {
  return new ApiError(404, { error: "not found" });
}

test("one failed read of the list keeps the rows the other reads returned and says so in one line", async () => {
  const failed = spyOn(api, "listCommentThreads").mockRejectedValue(absent());
  try {
    const client = seededClient({});
    client.removeQueries({ queryKey: issueCommentThreadsQuery(ISSUE.key).queryKey });
    client.setQueryData(
      issueMessageThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
      page(AGENT_MESSAGES, false)
    );
    const list = hookOf("all", client);
    await waitFor(() => expect(list.current.partFailed).toBe(true));
    expect([list.current.pending, list.current.error]).toEqual([false, false]);
    const message = AGENT_MESSAGES[0]?.message.id;
    expect(list.current.rows.map(entryRecord)).toEqual([message]);

    render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1`]}>
        <QueryClientProvider client={client}>
          <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    expect(await screen.findByText("Couldn't load some of this issue's threads.")).toBeTruthy();
    expect(screen.queryByText("Couldn't load this issue's threads.")).toBeNull();
    expect(document.querySelectorAll("[data-issue-threads-list] [data-inbox-row]")).toHaveLength(1);
  } finally {
    failed.mockRestore();
  }
});

test("the list fails as a whole only when every read of it fails", async () => {
  const spies = [
    spyOn(api, "listCommentThreads").mockRejectedValue(absent()),
    spyOn(api, "listMessageThreads").mockRejectedValue(absent()),
    spyOn(api, "listAskThreads").mockRejectedValue(absent()),
  ];
  try {
    const client = seededClient({});
    for (const query of [
      issueCommentThreadsQuery(ISSUE.key),
      issueMessageThreadsQuery(ISSUE.key, { person: "in" }),
      issueAskThreadsQuery(ISSUE.key),
    ]) {
      client.removeQueries({ queryKey: query.queryKey });
    }
    const list = hookOf("all", client);
    await waitFor(() => expect(list.current.error).toBe(true));
    expect([list.current.pending, list.current.partFailed]).toEqual([false, false]);
  } finally {
    for (const spy of spies) spy.mockRestore();
  }
});

test("rows a refetch pushes past the loaded pages come back with the next page, with no press", async () => {
  const next = spyOn(api, "listCommentThreads").mockResolvedValue({
    before: null,
    remaining: 0,
    threads: [commentThread("c-3", 3)],
  });
  try {
    const client = seededClient({
      comments: [commentThread("c-5", 5), commentThread("c-4", 4), commentThread("c-3", 3)],
      more: true,
    });
    client.setQueryData(
      issueCommentThreadsQuery(ISSUE.key).queryKey,
      page(
        [commentThread("c-5", 5), commentThread("c-4", 4), commentThread("c-3", 3)],
        true,
        positionOf("c-3", 3)
      )
    );
    const list = hookOf("all", client);
    expect(list.current.rows.map(entryRecord)).toEqual(["c-5", "c-4", "c-3"]);
    expect(next).not.toHaveBeenCalled();

    await act(async () => {
      client.setQueryData(
        issueCommentThreadsQuery(ISSUE.key).queryKey,
        page(
          [commentThread("c-6", 6), commentThread("c-5", 5), commentThread("c-4", 4)],
          true,
          positionOf("c-4", 4)
        )
      );
    });
    await waitFor(() => expect(next).toHaveBeenCalledTimes(1));
    expect(next.mock.calls[0]?.[1]).toMatchObject({ before: positionOf("c-4", 4) });
    await waitFor(() =>
      expect(list.current.rows.map(entryRecord)).toEqual(["c-6", "c-5", "c-4", "c-3"])
    );
  } finally {
    next.mockRestore();
  }
});

test("the next page that a refetch calls for is asked once while the network is away, and read once when it is back", async () => {
  const next = spyOn(api, "listCommentThreads").mockResolvedValue({
    before: null,
    remaining: 0,
    threads: [commentThread("c-3", 3)],
  });
  restores.push(next);
  const { queryKey } = issueCommentThreadsQuery(ISSUE.key);
  const client = seededClient({});
  client.setQueryData(
    queryKey,
    page([commentThread("c-4", 4), commentThread("c-3", 3)], true, positionOf("c-3", 3))
  );
  const { rerender, result: list } = renderHook(
    () => useIssueThreads(ISSUE, "all", "alice"),
    within(client)
  );
  let started = 0;
  const stop = client.getQueryCache().subscribe((event) => {
    if (event.type === "updated" && event.action.type === "fetch") started += 1;
  });
  restores.push({ mockRestore: stop });

  act(() => onlineManager.setOnline(false));
  await act(async () => {
    client.setQueryData(
      queryKey,
      page([commentThread("c-5", 5), commentThread("c-4", 4)], true, positionOf("c-4", 4))
    );
  });
  for (const _redraw of [1, 2, 3]) await act(async () => rerender());
  expect(started).toBe(1);
  expect(next).not.toHaveBeenCalled();
  expect(list.current.moreReads.some(readOut)).toBe(true);
  expect(list.current.rows.map(entryRecord)).toEqual(["c-5", "c-4", "c-3"]);

  await act(async () => onlineManager.setOnline(true));
  await waitFor(() => expect(list.current.moreReads.some(readOut)).toBe(false));
  expect(next).toHaveBeenCalledTimes(1);
  expect(list.current.rows.map(entryRecord)).toEqual(["c-5", "c-4", "c-3"]);
});

test("Agents draws its handoffs when its message read fails, and its messages when its handoff read fails", async () => {
  const lostMessages = spyOn(api, "listMessageThreads").mockRejectedValue(absent());
  try {
    const client = seededClient({ handoffs: [handoff("handoff-kept", "2026-11-26T12:00:00Z")] });
    client.removeQueries({
      queryKey: issueMessageThreadsQuery(ISSUE.key, { person: "none" }).queryKey,
    });
    const list = hookOf("agents", client);
    await waitFor(() => expect(list.current.partFailed).toBe(true));
    expect([list.current.pending, list.current.error]).toEqual([false, false]);
    expect(list.current.rows.map(entryRecord)).toEqual(["handoff-kept"]);
  } finally {
    lostMessages.mockRestore();
  }

  const lostHandoffs = spyOn(api, "listHandoffs").mockRejectedValue(absent());
  try {
    const client = seededClient({});
    client.removeQueries({ queryKey: handoffsQuery(ISSUE.key).queryKey });
    const list = hookOf("agents", client);
    await waitFor(() => expect(list.current.partFailed).toBe(true));
    expect([list.current.pending, list.current.error]).toEqual([false, false]);
    expect(list.current.rows.map(entryRecord)).toEqual(
      AGENT_MESSAGES.map((thread) => thread.message.id)
    );
  } finally {
    lostHandoffs.mockRestore();
  }
});

test("a list that held every thread loads the next page, with no press, when a refetch says there are more", async () => {
  const next = spyOn(api, "listCommentThreads").mockResolvedValue({
    before: null,
    remaining: 0,
    threads: [commentThread("c-3", 3)],
  });
  try {
    const client = seededClient({ comments: [commentThread("c-4", 4), commentThread("c-3", 3)] });
    const list = hookOf("all", client);
    expect(list.current.rows.map(entryRecord)).toEqual(["c-4", "c-3"]);

    await act(async () => {
      client.setQueryData(
        issueCommentThreadsQuery(ISSUE.key).queryKey,
        page([commentThread("c-5", 5), commentThread("c-4", 4)], true)
      );
    });
    await waitFor(() => expect(next).toHaveBeenCalledTimes(1));
    expect(next.mock.calls[0]?.[1]).toMatchObject({ before: CURSOR });
    await waitFor(() => expect(list.current.rows.map(entryRecord)).toEqual(["c-5", "c-4", "c-3"]));
  } finally {
    next.mockRestore();
  }
});

test("Show more after a failed read loads the next page of the read that answered", async () => {
  const lost = spyOn(api, "listCommentThreads").mockRejectedValue(absent());
  const more = spyOn(api, "listMessageThreads").mockResolvedValue({
    before: null,
    remaining: 0,
    threads: [],
  });
  try {
    const client = seededClient({});
    client.removeQueries({ queryKey: issueCommentThreadsQuery(ISSUE.key).queryKey });
    client.setQueryData(
      issueMessageThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
      page(AGENT_MESSAGES, true)
    );
    const list = hookOf("all", client);
    await waitFor(() => expect(list.current.more).toBeDefined());
    expect(more).not.toHaveBeenCalled();

    await act(async () => list.current.more?.());
    await waitFor(() => expect(more).toHaveBeenCalledTimes(1));
    expect(more.mock.calls[0]?.[1]).toMatchObject({ before: CURSOR });
  } finally {
    lost.mockRestore();
    more.mockRestore();
  }
});

test("a page of older threads keeps every entry already drawn as the same object", async () => {
  const client = seededClient({
    comments: [commentThread("c-5", 5), commentThread("c-4", 4)],
    more: true,
  });
  const list = hookOf("all", client);
  const drawn = list.current.rows;
  expect(drawn.map(entryRecord)).toEqual(["c-5", "c-4"]);

  await act(async () => {
    client.setQueryData(issueCommentThreadsQuery(ISSUE.key).queryKey, {
      pageParams: [null, CURSOR],
      pages: [
        {
          before: CURSOR,
          remaining: 1,
          threads: [commentThread("c-5", 5), commentThread("c-4", 4)],
        },
        { before: null, remaining: 0, threads: [commentThread("c-3", 3)] },
      ],
    });
  });

  expect(list.current.rows.map(entryRecord)).toEqual(["c-5", "c-4", "c-3"]);
  expect(list.current.rows[0]).toBe(drawn[0]);
  expect(list.current.rows[1]).toBe(drawn[1]);
});

test("Retry after one failed read keeps the rows the other reads returned and the failure line until the read answers", async () => {
  const answer = Promise.withResolvers<CommentThreadPage>();
  const failed = spyOn(api, "listCommentThreads").mockRejectedValue(absent());
  try {
    const client = seededClient({});
    client.removeQueries({ queryKey: issueCommentThreadsQuery(ISSUE.key).queryKey });
    client.setQueryData(
      issueMessageThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
      page(AGENT_MESSAGES, false)
    );
    const message = AGENT_MESSAGES[0]?.message.id;
    render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1`]}>
        <QueryClientProvider client={client}>
          <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    expect(await screen.findByText("Couldn't load some of this issue's threads.")).toBeTruthy();
    const asked = failed.mock.calls.length;
    failed.mockReturnValue(answer.promise);
    act(() => screen.getByRole("button", { name: "Retry" }).click());
    await waitFor(() => expect(failed.mock.calls.length).toBeGreaterThan(asked));
    expect(screen.getByText("Couldn't load some of this issue's threads.")).toBeTruthy();
    expect(screen.queryByText("Loading threads…")).toBeNull();
    expect(
      [...document.querySelectorAll("[data-issue-threads-list] [data-inbox-row]")].map((row) =>
        row.getAttribute("data-inbox-row")
      )
    ).toEqual([`reply:${message}`]);

    await act(async () => answer.resolve(page([commentThread("c-9", 9)], false).pages[0]));
    await waitFor(() =>
      expect(screen.queryByText("Couldn't load some of this issue's threads.")).toBeNull()
    );
    expect(document.querySelectorAll("[data-issue-threads-list] [data-inbox-row]")).toHaveLength(2);
  } finally {
    failed.mockRestore();
  }

  const handoffAnswer = Promise.withResolvers<HandoffSummary[]>();
  const lostHandoffs = spyOn(api, "listHandoffs").mockRejectedValue(absent());
  try {
    const client = seededClient({});
    client.removeQueries({ queryKey: handoffsQuery(ISSUE.key).queryKey });
    const list = hookOf("agents", client);
    await waitFor(() => expect(list.current.partFailed).toBe(true));
    const askedHandoffs = lostHandoffs.mock.calls.length;
    lostHandoffs.mockReturnValue(handoffAnswer.promise);
    act(() => list.current.retry.onRetry());
    await waitFor(() => expect(lostHandoffs.mock.calls.length).toBeGreaterThan(askedHandoffs));
    expect([
      list.current.pending,
      list.current.partFailed,
      list.current.retry.reads.some(readOut),
    ]).toEqual([false, true, true]);
    expect(list.current.rows.map(entryRecord)).toEqual(
      AGENT_MESSAGES.map((thread) => thread.message.id)
    );
  } finally {
    lostHandoffs.mockRestore();
  }
});

test("Retry after a lost read whose answer has older pages offers Show more and reads no older page by itself", async () => {
  const pages: Record<string, CommentThreadPage> = {
    first: {
      before: positionOf("c-8", 8),
      remaining: 4,
      threads: [commentThread("c-9", 9), commentThread("c-8", 8)],
    },
    [positionOf("c-8", 8)]: {
      before: positionOf("c-6", 6),
      remaining: 2,
      threads: [commentThread("c-7", 7), commentThread("c-6", 6)],
    },
    [positionOf("c-6", 6)]: {
      before: null,
      remaining: 0,
      threads: [commentThread("c-5", 5), commentThread("c-4", 4)],
    },
  };
  const read = spyOn(api, "listCommentThreads").mockRejectedValue(absent());
  try {
    const client = seededClient({});
    client.removeQueries({ queryKey: issueCommentThreadsQuery(ISSUE.key).queryKey });
    client.setQueryData(
      issueMessageThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
      page(AGENT_MESSAGES, false)
    );
    const list = hookOf("all", client);
    await waitFor(() => expect(list.current.partFailed).toBe(true));
    read.mockImplementation(async (_key, query) => {
      const answer = pages[query?.before ?? "first"];
      if (answer === undefined) throw absent();
      return answer;
    });
    const asked = read.mock.calls.length;

    act(() => list.current.retry.onRetry());
    await waitFor(() => expect(list.current.partFailed).toBe(false));
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 50));
    });
    expect(
      read.mock.calls.slice(asked).map((call) => call[1]?.before ?? null),
      "the reads after Retry"
    ).toEqual([null]);
    expect(list.current.more).toBeDefined();
    expect(list.current.rows.map(entryRecord)).toContain("c-8");
    expect(list.current.rows.map(entryRecord)).not.toContain("c-7");
  } finally {
    read.mockRestore();
  }
});

test("a refetch that pushes a thread past the loaded page at the same time as the page's last row still loads the next page", async () => {
  const next = spyOn(api, "listCommentThreads").mockResolvedValue({
    before: null,
    remaining: 0,
    threads: [commentThread("t-1", 3)],
  });
  try {
    const client = seededClient({});
    client.setQueryData(
      issueCommentThreadsQuery(ISSUE.key).queryKey,
      page(
        [commentThread("new", 5), commentThread("t-9", 3), commentThread("t-1", 3)],
        true,
        positionOf("t-1", 3)
      )
    );
    const list = hookOf("all", client);
    expect(list.current.rows.map(entryRecord)).toEqual(["new", "t-1", "t-9"]);

    await act(async () => {
      client.setQueryData(
        issueCommentThreadsQuery(ISSUE.key).queryKey,
        page(
          [commentThread("newer", 6), commentThread("new", 5), commentThread("t-9", 3)],
          true,
          positionOf("t-9", 3)
        )
      );
    });
    await waitFor(() => expect(next).toHaveBeenCalledTimes(1));
    expect(next.mock.calls[0]?.[1]).toMatchObject({ before: positionOf("t-9", 3) });
    await waitFor(() =>
      expect(list.current.rows.map(entryRecord)).toEqual(["newer", "new", "t-1", "t-9"])
    );
  } finally {
    next.mockRestore();
  }
});

test("rows a refetch pushes past the loaded page stay drawn while the next page loads", async () => {
  const answer = Promise.withResolvers<CommentThreadPage>();
  const next = spyOn(api, "listCommentThreads").mockReturnValue(answer.promise);
  try {
    const client = seededClient({});
    client.setQueryData(
      issueCommentThreadsQuery(ISSUE.key).queryKey,
      page(
        [commentThread("c-5", 5), commentThread("c-4", 4), commentThread("c-3", 3)],
        true,
        positionOf("c-3", 3)
      )
    );
    const between = AGENT_MESSAGES[0];
    if (between === undefined) throw new Error("the recorded page holds no message thread");
    client.setQueryData(
      issueMessageThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
      page([{ ...between, last_activity_at: "2026-11-26T12:03:30.000Z" }], false)
    );
    const list = hookOf("all", client);
    const message = between.message.id;
    const before = list.current.rows.map(entryRecord);
    expect(before).toContain(message);
    expect(before).toContain("c-3");

    await act(async () => {
      client.setQueryData(
        issueCommentThreadsQuery(ISSUE.key).queryKey,
        page(
          [commentThread("c-6", 6), commentThread("c-5", 5), commentThread("c-4", 4)],
          true,
          positionOf("c-4", 4)
        )
      );
    });
    await waitFor(() => expect(next).toHaveBeenCalledTimes(1));
    expect(list.current.moreReads.some(readOut)).toBe(true);
    expect([...list.current.rows.map(entryRecord)].sort()).toEqual([...before, "c-6"].sort());

    await act(async () =>
      answer.resolve({ before: null, remaining: 0, threads: [commentThread("c-3", 3)] })
    );
    await waitFor(() => expect(list.current.moreReads.some(readOut)).toBe(false));
    expect([...list.current.rows.map(entryRecord)].sort()).toEqual([...before, "c-6"].sort());
  } finally {
    next.mockRestore();
  }
});

test("a resolved thread a refetch pushes past the loaded page stays Closed while the next page loads", async () => {
  const answer = Promise.withResolvers<CommentThreadPage>();
  const next = spyOn(api, "listCommentThreads").mockReturnValue(answer.promise);
  const plain = commentThread("c-3", 3);
  const resolved = { ...plain, comment: { ...plain.comment, resolved: true } };
  try {
    const client = seededClient({});
    client.setQueryData(
      issueCommentThreadsQuery(ISSUE.key).queryKey,
      page([commentThread("c-5", 5), commentThread("c-4", 4), resolved], true, positionOf("c-3", 3))
    );
    const list = hookOf("all", client);
    expect(list.current.closed.has("c-3")).toBe(true);

    await act(async () => {
      client.setQueryData(
        issueCommentThreadsQuery(ISSUE.key).queryKey,
        page(
          [commentThread("c-6", 6), commentThread("c-5", 5), commentThread("c-4", 4)],
          true,
          positionOf("c-4", 4)
        )
      );
    });
    await waitFor(() => expect(next).toHaveBeenCalledTimes(1));
    expect(list.current.moreReads.some(readOut)).toBe(true);
    expect(list.current.rows.map(entryRecord)).toContain("c-3");
    expect(list.current.closed.has("c-3"), "the pushed thread while the page loads").toBe(true);

    await act(async () => answer.resolve({ before: null, remaining: 0, threads: [resolved] }));
    await waitFor(() => expect(list.current.moreReads.some(readOut)).toBe(false));
    expect(list.current.closed.has("c-3")).toBe(true);
  } finally {
    next.mockRestore();
  }
});

test("a row far from the screen is held as a line of its subject until it comes near, a row on the screen stays drawn, a row that goes far is held again at its drawn height, the newest row is always drawn, and a row keeps its element while it is held and drawn", async () => {
  const control = installIntersectionObserver();
  const measure = Element.prototype.getBoundingClientRect;
  Element.prototype.getBoundingClientRect = function (this: Element) {
    if (this.hasAttribute("data-issue-threads-scroller")) return new DOMRect(0, 0, 800, 600);
    const row = this.getAttribute("data-inbox-row");
    if (row === null) return measure.call(this);
    return new DOMRect(0, row === "reply:far-21" ? 100 : 1_000, 800, 73);
  };
  try {
    const threads = Array.from({ length: 30 }, (_, index) =>
      commentThread(`far-${index}`, 59 - index)
    );
    render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1`]}>
        <QueryClientProvider client={seededClient({ comments: threads })}>
          <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const held = () =>
      [...document.querySelectorAll("[data-inbox-row-held]")].map((row) =>
        row.getAttribute("data-inbox-row")
      );
    const rowOf = (id: string) => {
      const row = document.querySelector<HTMLElement>(`[data-inbox-row="reply:${id}"]`);
      if (row === null) throw new Error(`${id} has no row`);
      return row;
    };
    await waitFor(() =>
      expect(held()).toEqual(
        [20, 22, 23, 24, 25, 26, 27, 28, 29].map((index) => `reply:far-${index}`)
      )
    );
    const far = threads[25];
    if (far === undefined) throw new Error("the seed has no 26th thread");
    expect(rowOf("far-25").textContent).toBe(
      issueThreadRow(ISSUE, { kind: "comment", row: far }).subject
    );

    const heldRow = rowOf("far-25");
    act(() => control.show(rowOf("far-25")));
    await waitFor(() => expect(held()).not.toContain("reply:far-25"));
    expect(rowOf("far-25").hasAttribute("data-inbox-row-held")).toBe(false);
    expect(rowOf("far-25"), "the drawn row is the element that was held").toBe(heldRow);

    const scroller = document.querySelector("[data-issue-threads-scroller]");
    if (scroller === null) throw new Error("the list has no scroller");
    const drawnRow = rowOf("far-1");
    act(() => {
      control.away(rowOf("far-0"), 5, scroller);
      control.away(rowOf("far-1"), 5, scroller);
      control.away(rowOf("far-21"), 5, scroller);
    });
    await waitFor(() => expect(held()).toContain("reply:far-1"));
    expect(held()).toContain("reply:far-21");
    expect(rowOf("far-1").style.height).toBe("73px");
    expect(rowOf("far-1"), "the held row is the element that was drawn").toBe(drawnRow);
    expect(held(), "the newest row stays drawn in full").not.toContain("reply:far-0");
  } finally {
    Element.prototype.getBoundingClientRect = measure;
    control.restore();
  }
});

function drawThreadsTab(count: number): void {
  const threads = Array.from({ length: count }, (_, index) =>
    commentThread(`far-${index}`, 59 - index)
  );
  render(
    <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1`]}>
      <QueryClientProvider client={seededClient({ comments: threads })}>
        <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function heldRows(): (string | null)[] {
  return [...document.querySelectorAll("[data-inbox-row-held]")].map((row) =>
    row.getAttribute("data-inbox-row")
  );
}

function threadsRow(id: string): HTMLElement {
  const row = document.querySelector<HTMLElement>(`[data-inbox-row="reply:${id}"]`);
  if (row === null) throw new Error(`${id} has no row`);
  return row;
}

test("a held row stays in the accessibility tree, a held row that takes the focus is drawn, and a row that holds the focus stays drawn and keeps it when it goes far", async () => {
  const control = installIntersectionObserver();
  const measure = Element.prototype.getBoundingClientRect;
  Element.prototype.getBoundingClientRect = function (this: Element) {
    if (this.hasAttribute("data-issue-threads-scroller")) return new DOMRect(0, 0, 800, 600);
    if (!this.hasAttribute("data-inbox-row")) return measure.call(this);
    return new DOMRect(0, 1_000, 800, 73);
  };
  try {
    drawThreadsTab(30);
    await waitFor(() => expect(heldRows()).toHaveLength(10));
    const list = screen.getByRole("list", { name: "Threads" });
    expect(
      inside(list)
        .getAllByRole("listitem")
        .filter((item) => item.hasAttribute("data-inbox-row")),
      "the rows in the accessibility tree"
    ).toHaveLength(30);

    const heldRow = threadsRow("far-25");
    act(() => heldRow.focus());
    await waitFor(() => expect(heldRows()).not.toContain("reply:far-25"));
    expect(document.activeElement).toBe(heldRow);

    const scroller = document.querySelector("[data-issue-threads-scroller]");
    if (scroller === null) throw new Error("the list has no scroller");
    const control2 = threadsRow("far-2");
    const focused = threadsRow("far-1").querySelector<HTMLElement>("a[href], button");
    if (focused === null) throw new Error("the drawn row has no control");
    act(() => focused.focus());
    act(() => {
      control.away(threadsRow("far-1"), 5, scroller);
      control.away(control2, 5, scroller);
    });
    await waitFor(() => expect(heldRows()).toContain("reply:far-2"));
    expect(heldRows(), "the row that holds the focus").not.toContain("reply:far-1");
    expect(document.activeElement).toBe(focused);
  } finally {
    Element.prototype.getBoundingClientRect = measure;
    control.restore();
  }
});

test("a held row takes the height of the rows drawn at the list's new width once the list's width changes", async () => {
  const control = installIntersectionObserver();
  const sizes = installResizeObserver();
  const measure = Element.prototype.getBoundingClientRect;
  let tall = 73;
  Element.prototype.getBoundingClientRect = function (this: Element) {
    if (this.hasAttribute("data-issue-threads-scroller")) return new DOMRect(0, 0, 800, 600);
    if (!this.hasAttribute("data-inbox-row")) return measure.call(this);
    return new DOMRect(0, 1_000, 800, tall);
  };
  try {
    drawThreadsTab(30);
    await waitFor(() => expect(heldRows()).toHaveLength(10));
    const scroller = document.querySelector("[data-issue-threads-scroller]");
    if (scroller === null) throw new Error("the list has no scroller");
    act(() => control.away(threadsRow("far-1"), 5, scroller));
    await waitFor(() => expect(heldRows()).toContain("reply:far-1"));
    expect(threadsRow("far-1").style.height).toBe("73px");

    const list = screen.getByRole("list", { name: "Threads" });
    Object.defineProperty(list, "clientWidth", { configurable: true, value: 420 });
    tall = 40;
    sizes.resize(list);
    expect(threadsRow("far-1").style.height, "a row drawn at the old width").toBe("40px");
    expect(threadsRow("far-25").style.height, "a row never drawn").toBe("40px");
  } finally {
    Element.prototype.getBoundingClientRect = measure;
    control.restore();
    sizes.restore();
  }
});

test("a scroll draws the held rows on the screen and two screens above it before it returns and leaves the scroller where the reader put it, a scroll that reached the end keeps the end in view, and Home and End go to the top and the end at once", async () => {
  const control = installIntersectionObserver();
  const measure = Element.prototype.getBoundingClientRect;
  const tall = (element: Element) => {
    if (element.hasAttribute("data-issue-threads-read")) return 0;
    return element.hasAttribute("data-inbox-row-held") ? 40 : 73;
  };
  const scrollerOf = () => document.querySelector<HTMLElement>("[data-issue-threads-scroller]");
  Element.prototype.getBoundingClientRect = function (this: Element) {
    if (this.hasAttribute("data-issue-threads-scroller")) return new DOMRect(0, 0, 800, 100);
    const list = this.parentElement;
    if (list?.getAttribute("aria-label") !== "Threads") return measure.call(this);
    let top = -(scrollerOf()?.scrollTop ?? 0);
    for (const row of Array.from(list.children)) {
      if (row === this) break;
      top += tall(row);
    }
    return new DOMRect(0, top, 800, tall(this));
  };
  try {
    const threads = Array.from({ length: 30 }, (_, index) =>
      commentThread(`far-${index}`, 59 - index)
    );
    render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1`]}>
        <QueryClientProvider client={seededClient({ comments: threads })}>
          <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const held = () =>
      [...document.querySelectorAll("[data-inbox-row-held]")].map((row) =>
        row.getAttribute("data-inbox-row")
      );
    const ids = (from: number, to: number) =>
      Array.from({ length: to - from + 1 }, (_, index) => `reply:far-${from + index}`);
    await waitFor(() => expect(held()).toEqual(ids(20, 29)));
    const scroller = scrollerOf();
    if (scroller === null) throw new Error("the list has no scroller");
    const rows = () => Array.from(scroller.querySelectorAll("ul[aria-label='Threads'] > li"));
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 100 });
    Object.defineProperty(scroller, "scrollHeight", {
      configurable: true,
      get: () => rows().reduce((sum, row) => sum + tall(row), 0),
    });

    act(() => {
      scroller.scrollTop = 1_580;
      scroller.dispatchEvent(new Event("scroll"));
    });
    expect(held(), "the rows on the screen and two screens above it are drawn").toEqual(
      ids(26, 29)
    );
    expect(scroller.scrollTop, "the scroller stays where the reader put it").toBe(1_580);

    act(() => {
      scroller.scrollTop = scroller.scrollHeight - 100;
      scroller.dispatchEvent(new Event("scroll"));
    });
    expect(held()).toEqual([]);
    expect(scroller.scrollTop, "the end stays in view").toBe(scroller.scrollHeight);

    const row = scroller.querySelector("[data-inbox-row]");
    if (row === null) throw new Error("the list has no row");
    act(() => {
      row.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Home" })
      );
    });
    expect(scroller.scrollTop).toBe(0);
    const end = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "End" });
    act(() => {
      row.dispatchEvent(end);
    });
    expect(scroller.scrollTop).toBe(scroller.scrollHeight);
    expect(end.defaultPrevented, "the browser does not also scroll").toBe(true);
    act(() => {
      row.dispatchEvent(
        new KeyboardEvent("keydown", {
          bubbles: true,
          cancelable: true,
          ctrlKey: true,
          key: "Home",
        })
      );
    });
    expect(scroller.scrollTop, "Ctrl+Home goes to the top as Home does").toBe(0);
    act(() => {
      row.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ctrlKey: true, key: "End" })
      );
    });
    expect(scroller.scrollTop, "Ctrl+End goes to the end as End does").toBe(scroller.scrollHeight);
  } finally {
    Element.prototype.getBoundingClientRect = measure;
    control.restore();
  }
});
function issueEvent(seq: number, created_at: string): DispatchEvent {
  return {
    actor: { id: "bob", kind: "user" },
    created_at,
    id: seq,
    issue_key: ISSUE.key,
    notify: false,
    payload: {},
    seq,
    type: "comment.created",
  } as DispatchEvent;
}

function issueState(lastReadSeq: number): UserIssueState {
  return { dismissed: [], last_read_seq: lastReadSeq, pinned: false, seq: 0 };
}

async function rowDrawn(id: string): Promise<HTMLElement> {
  return waitFor(() => {
    const row = document.querySelector<HTMLElement>(
      `[data-issue-threads-list] [data-inbox-row="${id}"]`
    );
    if (row === null) throw new Error(`the list draws no row ${id}`);
    return row;
  });
}

function watchers(viewport: IntersectionControl, element: Element): number {
  return viewport.observed().filter((observed) => observed === element).length;
}

function readSeeds(client: QueryClient) {
  client.setQueryData(userStateQuery().queryKey, { [ISSUE.key]: issueState(1) });
  client.setQueryData(["events", ISSUE.key, "head"], [issueEvent(7, "2026-11-26T12:05:00Z")]);
  client.setQueryData(["events", ISSUE.key, "unread-boundary", 1], []);
  client.setQueryData(["events", ISSUE.key, "unread-boundary", 7], []);
}

function drawThreads(client: QueryClient, search = "") {
  return render(
    <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1${search}`]}>
      <QueryClientProvider client={client}>
        <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("All's newest row on screen for a second marks the issue read through its newest event, and Waiting on me marks nothing", async () => {
  const viewport = installIntersectionObserver();
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState(input.last_read_seq ?? 0)
  );
  try {
    const client = seededClient({
      comments: [commentThread("c-5", 5), commentThread("c-4", 4)],
      replies: [unread("message", "healthy-message")],
    });
    client.setQueryData(userStateQuery().queryKey, { [ISSUE.key]: issueState(1) });
    client.setQueryData(["events", ISSUE.key, "unread-boundary", 7], []);
    client.setQueryData(["events", ISSUE.key, "head"], [issueEvent(7, "2026-11-26T12:05:00Z")]);
    client.setQueryData(["events", ISSUE.key, "unread-boundary", 1], []);
    const view = drawThreads(client);
    const newest = await rowDrawn("reply:c-5");
    const older = await rowDrawn("reply:c-4");
    await waitFor(() => expect(watchers(viewport, newest)).toBe(watchers(viewport, older) + 1));
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, newest, { height: 120 });
      await jump(1_000);
    } finally {
      realClock();
    }
    expect(putIssueState.mock.calls).toEqual([[ISSUE.key, { last_read_seq: 7 }, keyedAttempt]]);
    view.unmount();

    putIssueState.mockClear();
    const unreadAgain = seededClient({
      comments: [commentThread("c-5", 5), commentThread("c-4", 4)],
      replies: [unread("message", "healthy-message")],
    });
    readSeeds(unreadAgain);
    drawThreads(unreadAgain, "&section=waiting");
    const waiting = await rowDrawn("reply:healthy-message");
    await act(async () => {});
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, waiting, { height: 120 });
      await jump(1_000);
    } finally {
      realClock();
    }
    expect(putIssueState).not.toHaveBeenCalled();
  } finally {
    putIssueState.mockRestore();
    viewport.restore();
  }
});

test("the newest row a pixel inside the list's lower edge marks nothing read, and marks the issue read once it is in view", async () => {
  const viewport = installIntersectionObserver();
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState(input.last_read_seq ?? 0)
  );
  try {
    const client = seededClient({ comments: [commentThread("c-5", 5), commentThread("c-4", 4)] });
    readSeeds(client);
    drawThreads(client);
    const newest = await rowDrawn("reply:c-5");
    const older = await rowDrawn("reply:c-4");
    await waitFor(() => expect(watchers(viewport, newest)).toBe(watchers(viewport, older) + 1));
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, newest, { height: 120, visible: 1 });
      await jump(5_000);
      expect(putIssueState).not.toHaveBeenCalled();
      await dwellOn(viewport, newest, { height: 120 });
      await jump(1_000);
    } finally {
      realClock();
    }
    expect(putIssueState.mock.calls).toEqual([[ISSUE.key, { last_read_seq: 7 }, keyedAttempt]]);
  } finally {
    putIssueState.mockRestore();
    viewport.restore();
  }
});

test("while a refresh of the cached list fails, All marks nothing read, and marks the issue read once a refresh answers", async () => {
  const viewport = installIntersectionObserver();
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState(input.last_read_seq ?? 0)
  );
  const comments = [commentThread("c-5", 5), commentThread("c-4", 4)];
  const refresh = spyOn(api, "listCommentThreads").mockRejectedValue(absent());
  try {
    const client = seededClient({ comments });
    readSeeds(client);
    drawThreads(client);
    const newest = await rowDrawn("reply:c-5");
    const key = issueCommentThreadsQuery(ISSUE.key).queryKey;
    await act(() => client.invalidateQueries({ queryKey: key }));
    await waitFor(() => expect(client.getQueryState(key)?.status).toBe("error"));
    const older = await rowDrawn("reply:c-4");
    expect(await rowDrawn("reply:c-5")).toBe(newest);
    expect(watchers(viewport, newest)).toBe(watchers(viewport, older));
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, newest, { height: 120 });
      await jump(1_000);
    } finally {
      realClock();
    }
    expect(putIssueState).not.toHaveBeenCalled();

    refresh.mockResolvedValue({ before: null, remaining: 0, threads: comments });
    await act(() => client.invalidateQueries({ queryKey: key }));
    await waitFor(() => expect(client.getQueryState(key)?.status).toBe("success"));
    await waitFor(() => expect(watchers(viewport, newest)).toBe(watchers(viewport, older) + 1));
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, newest, { height: 120 });
      await jump(1_000);
    } finally {
      realClock();
    }
    expect(putIssueState.mock.calls).toEqual([[ISSUE.key, { last_read_seq: 7 }, keyedAttempt]]);
  } finally {
    refresh.mockRestore();
    putIssueState.mockRestore();
    viewport.restore();
  }
});

test("away from the top of the list, Jump to latest counts the rows since the issue was read and takes the reader back to the newest", async () => {
  const client = seededClient({
    comments: [commentThread("c-5", 5), commentThread("c-4", 4), commentThread("c-3", 3)],
  });
  client.setQueryData(
    ["events", ISSUE.key, "unread-boundary", 0],
    [issueEvent(2, "2026-11-26T12:04:00Z")]
  );
  drawThreads(client);
  await waitFor(() =>
    expect(document.querySelector('[data-inbox-row="reply:c-3"]')).not.toBeNull()
  );
  const scroller = document.querySelector<HTMLElement>("[data-issue-threads-scroller]");
  if (scroller === null) throw new Error("the tab has no list scroller");
  const scrolledTo: unknown[] = [];
  scroller.scrollTo = ((options: unknown) => scrolledTo.push(options)) as typeof scroller.scrollTo;
  expect(screen.queryByRole("button", { name: /^Jump to latest/u })).toBeNull();

  Object.defineProperty(scroller, "scrollTop", { configurable: true, value: 600 });
  act(() => {
    scroller.dispatchEvent(new Event("scroll"));
  });
  const jumpTo = await screen.findByRole("button", { name: "Jump to latest · 2 new" });
  act(() => jumpTo.click());

  expect(scrolledTo).toEqual([{ top: 0 }]);
  expect(document.activeElement).toBe(document.querySelector('[data-inbox-row="reply:c-5"]'));
  Object.defineProperty(scroller, "scrollTop", { configurable: true, value: 0 });
  act(() => {
    scroller.dispatchEvent(new Event("scroll"));
  });
  await waitFor(() =>
    expect(screen.queryByRole("button", { name: /^Jump to latest/u })).toBeNull()
  );
});

test("Home on a focused Jump to latest leaves the focus on the list's first row", async () => {
  const user = userEvent.setup();
  drawThreads(seededClient({ comments: [commentThread("c-5", 5), commentThread("c-4", 4)] }));
  const first = await rowDrawn("reply:c-5");
  const scroller = document.querySelector<HTMLElement>("[data-issue-threads-scroller]");
  if (scroller === null) throw new Error("the tab has no list scroller");
  let scrollTop = 600;
  Object.defineProperty(scroller, "scrollTop", {
    configurable: true,
    get: () => scrollTop,
    set: (top: number) => {
      scrollTop = top;
      act(() => {
        scroller.dispatchEvent(new Event("scroll"));
      });
    },
  });
  act(() => {
    scroller.dispatchEvent(new Event("scroll"));
  });
  const jumpTo = await screen.findByRole("button", { name: /^Jump to latest/u });
  act(() => jumpTo.focus());
  await user.keyboard("{Home}");
  await waitFor(() => expect(jumpTo.isConnected).toBe(false));

  expect(scrollTop).toBe(0);
  expect(document.activeElement).toBe(first);
});

test("while one read of the list has failed, All draws no read mark and marks nothing read", async () => {
  const viewport = installIntersectionObserver();
  const missing = spyOn(api, "listCommentThreads").mockRejectedValue(absent());
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState(input.last_read_seq ?? 0)
  );
  try {
    const client = seededClient({});
    client.removeQueries({ queryKey: issueCommentThreadsQuery(ISSUE.key).queryKey });
    client.setQueryData(
      issueMessageThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
      page(AGENT_MESSAGES, false)
    );
    client.setQueryData(userStateQuery().queryKey, { [ISSUE.key]: issueState(1) });
    client.setQueryData(["events", ISSUE.key, "head"], [issueEvent(7, "2026-11-26T12:05:00Z")]);
    client.setQueryData(["events", ISSUE.key, "unread-boundary", 1], []);
    client.setQueryData(["events", ISSUE.key, "unread-boundary", 7], []);
    drawThreads(client);
    expect(await screen.findByText("Couldn't load some of this issue's threads.")).toBeTruthy();
    const only = await waitFor(() => {
      const row = document.querySelector("[data-issue-threads-list] [data-inbox-row]");
      if (row === null) throw new Error("the list draws no row");
      return row;
    });
    const dwell = async () => {
      jest.useFakeTimers();
      try {
        await dwellOn(viewport, only, { height: 120 });
        await jump(1_000);
      } finally {
        realClock();
      }
    };
    await dwell();
    expect(putIssueState).not.toHaveBeenCalled();

    act(() => onlineManager.setOnline(false));
    act(() => screen.getByRole("button", { name: "Retry" }).click());
    await screen.findByRole("button", { name: "Retrying…" });
    await dwell();
    expect(putIssueState).not.toHaveBeenCalled();
  } finally {
    missing.mockRestore();
    putIssueState.mockRestore();
    viewport.restore();
  }
});

test("sorted by Type, the newest thread's row is the one watched for the read mark and Jump to latest takes the reader there", async () => {
  const viewport = installIntersectionObserver();
  const client = seededClient({
    comments: [commentThread("newest-comment", 5), commentThread("old-comment", 3)],
  });
  const read = askBody as unknown as AskRead;
  client.setQueryData(
    issueAskThreadsQuery(ISSUE.key).queryKey,
    page(
      [
        {
          ...read.ask,
          approval: undefined,
          block_artifact: undefined,
          id: "older-ask",
          issue_key: ISSUE.key,
          last_activity_at: "2026-11-26T12:04:00Z",
          last_reply: null,
          thread: { ...read, replies: [] },
        },
      ],
      false
    )
  );
  readSeeds(client);
  drawThreads(client, "&sort=type");
  await waitFor(() =>
    expect(document.querySelectorAll("[data-issue-threads-list] [data-inbox-row]")).toHaveLength(3)
  );
  const drawn = [...document.querySelectorAll("[data-issue-threads-list] [data-inbox-row]")];
  expect(drawn[0]?.getAttribute("data-inbox-row")).toBe("older-ask");
  const newest = await rowDrawn("reply:newest-comment");
  const top = await rowDrawn("older-ask");
  try {
    await waitFor(() => expect(watchers(viewport, newest)).toBe(watchers(viewport, top) + 1));
  } finally {
    viewport.restore();
  }

  const scroller = document.querySelector<HTMLElement>("[data-issue-threads-scroller]");
  if (scroller === null) throw new Error("the tab has no list scroller");
  scroller.scrollTo = (() => undefined) as typeof scroller.scrollTo;
  Object.defineProperty(scroller, "scrollTop", { configurable: true, value: 600 });
  act(() => {
    scroller.dispatchEvent(new Event("scroll"));
  });
  const jumpTo = await screen.findByRole("button", { name: /^Jump to latest/u });
  act(() => jumpTo.click());
  expect(document.activeElement).toBe(newest);
});

test("with the issue's newest thread filtered out, Jump to latest takes the reader to the newest thread the list shows, not to its first row", async () => {
  const newest = commentThread("closed-newest", 5);
  const client = seededClient({
    comments: [
      { ...newest, comment: { ...newest.comment, resolved: true } },
      commentThread("shown-newest", 4),
    ],
  });
  const read = askBody as unknown as AskRead;
  client.setQueryData(
    issueAskThreadsQuery(ISSUE.key).queryKey,
    page(
      [
        {
          ...read.ask,
          approval: undefined,
          block_artifact: undefined,
          id: "older-ask",
          issue_key: ISSUE.key,
          last_activity_at: "2026-11-26T12:03:00Z",
          last_reply: null,
          thread: { ...read, replies: [] },
        },
      ],
      false
    )
  );
  readSeeds(client);
  drawThreads(client, "&sort=type&state=open");
  await waitFor(() =>
    expect(
      [...document.querySelectorAll("[data-issue-threads-list] [data-inbox-row]")].map((row) =>
        row.getAttribute("data-inbox-row")
      )
    ).toEqual(["older-ask", "reply:shown-newest"])
  );
  const scroller = document.querySelector<HTMLElement>("[data-issue-threads-scroller]");
  if (scroller === null) throw new Error("the tab has no list scroller");
  scroller.scrollTo = (() => undefined) as typeof scroller.scrollTo;
  Object.defineProperty(scroller, "scrollTop", { configurable: true, value: 600 });
  act(() => {
    scroller.dispatchEvent(new Event("scroll"));
  });
  const jumpTo = await screen.findByRole("button", { name: /^Jump to latest/u });
  act(() => jumpTo.click());
  expect(document.activeElement).toBe(await rowDrawn("reply:shown-newest"));
});
