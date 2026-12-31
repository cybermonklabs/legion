import { afterEach, expect, jest, spyOn } from "bun:test";
import type { CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import {
  type InfiniteData,
  onlineManager,
  QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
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
  askThreadQuery,
  handoffQuery,
  handoffsQuery,
  inboxQuery,
  issueQuery,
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
  IssueDetails,
  MessageRead,
  MyReplyRow,
  MyReplyThreadRow,
  UserIssueState,
} from "../../api/types";
import { readOut } from "../../components/read-button";
import { dashboardRepliesQuery } from "../dashboard/unread-replies";
import askBody from "../issue-page/threads/fixtures/ask.json";
import commentBody from "../issue-page/threads/fixtures/comment-head.json";
import commentsBody from "../issue-page/threads/fixtures/comments-in.json";
import messageRootBody from "../issue-page/threads/fixtures/message-root.json";
import messagesInBody from "../issue-page/threads/fixtures/messages-in.json";
import agentMessagesBody from "../issue-page/threads/fixtures/messages-none.json";
import { askQuery, commentQuery, messageQuery } from "../refs/reference-target";
import { issueThreadRow } from "./issue-thread-rows";
import ThreadsTab from "./ThreadsTab";
import { threadEventsQuery } from "./thread-events";
import {
  entryRecord,
  type IssueHandoffEntry,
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
const MESSAGES_IN = (messagesInBody as unknown as MessageThreadPage).threads ?? [];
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
  readonly events?: readonly DispatchEvent[];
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
        retryDelay: 0,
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
  client.setQueryData(threadEventsQuery(ISSUE.key).queryKey, {
    pageParams: [null],
    pages: [[...(seed.events ?? [])]],
  });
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
  expect(screen.getByRole("button", { name: "Show more" })).toBeTruthy();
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
const readOutage = () => new ApiError(503, { error: "unavailable" }, 0);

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

function stubThreadFeed() {
  restores.push(
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getIssueEvents").mockResolvedValue([])
  );
}

async function drawThreadsWith(control: string, search = "") {
  const client = appQueryClient();
  clients.push(client);
  stubThreadFeed();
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

function focusedRowId(): string | undefined {
  return document.activeElement?.closest<HTMLElement>("[data-inbox-row]")?.dataset.inboxRow;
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
    during: ["reply:healthy-message"],
    failing: ["ask root", "comment root"],
    half: ["reply:detail-ask", "reply:healthy-message"],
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

test("a failed refresh of the list beside failed roots stands in one line, and its Retry reads both", async () => {
  const user = userEvent.setup();
  const reads = stubThreadsReads(
    ["ask root", "comment root"],
    [...UNREAD, unread("comment", "detail-comment")]
  );
  const { client, control: retry } = await drawThreadsWith("Retry", "&section=waiting");
  expect(screen.getByText("Couldn't load the state of some threads.")).toBeInTheDocument();
  const outage = readOutage();
  const inbox = spyOn(api, "getInbox").mockRejectedValue(outage);
  restores.push(inbox);
  const before = inbox.mock.calls.length;
  await act(async () => {
    await expect(client.fetchQuery({ ...inboxQuery(), retry: false, staleTime: 0 })).rejects.toBe(
      outage
    );
  });
  expect(inbox).toHaveBeenCalledTimes(before + 1);
  expect(screen.getAllByRole("alert")).toHaveLength(1);
  expect(screen.getByRole("alert")).toHaveTextContent("Couldn't refresh this issue's threads.");
  inbox.mockResolvedValue([]);
  act(() => retry.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => {
    expect(reads.asked()["ask root"]).toBe(2);
    expect(reads.asked()["comment root"]).toBe(2);
  });
  expectHeld(retry, "Retry", "Retrying…");
  expect(inbox).toHaveBeenCalledTimes(before + 2);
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

test("Show more keeps the focus while the last page is out, sends one read for two presses and gives the focus to the first thread it added as it goes", async () => {
  const user = userEvent.setup();
  const page = stubLastPage();
  const { control: more } = await drawThreadsWith("Show more");
  await pressHeld(user, more, { name: "Show more", sent: page.sent });
  expect(more).toHaveTextContent("Loading more threads…");
  expect(threadRowIds()).toEqual(["reply:newest-comment"]);

  await page.answer();
  await waitFor(() => expect(more.isConnected).toBe(false));
  await afterFrameAndTasks();
  expect(threadRowIds()).toEqual(["reply:newest-comment", "reply:oldest-comment"]);
  expect(page.sent()).toBe(1);
  expect(focusedRowId()).toBe("reply:oldest-comment");
});

test("Show more that draws the last loaded threads reads nothing, goes and gives the focus to the first thread it added", async () => {
  const user = userEvent.setup();
  stubThreadsReads([]);
  const comments = spyOn(api, "listCommentThreads").mockResolvedValue({
    ...NO_THREADS,
    threads: Array.from({ length: 25 }, (_, at) => commentThread(`c-${at}`, 59 - at)),
  });
  restores.push(comments);
  const { control: more } = await drawThreadsWith("Show more (5 left)");
  expect(threadRowIds()).toHaveLength(20);
  const read = comments.mock.calls.length;
  act(() => more.focus());
  await user.keyboard("{Enter}");
  expect(more.isConnected).toBe(false);
  await afterFrameAndTasks();
  expect(threadRowIds()).toHaveLength(25);
  expect(comments.mock.calls.length).toBe(read);
  expect(focusedRowId()).toBe("reply:c-20");
});

test("Show more pressed over no row keeps the focus as the first row moves it into the list while one more page is out, and gives it to that row as it goes", async () => {
  const user = userEvent.setup();
  stubThreadsReads([]);
  const daemons = commentThread("daemon", 59);
  const second = Promise.withResolvers<CommentThreadPage>();
  const third = Promise.withResolvers<CommentThreadPage>();
  const comments = spyOn(api, "listCommentThreads").mockImplementation(async (_key, query) => {
    if (query?.before === positionOf("first", 40)) return third.promise;
    if (query?.before !== undefined) return second.promise;
    const author = { id: "legion-daemon:CORE", kind: "session" as const };
    return {
      before: positionOf("daemon", 59),
      remaining: 2,
      threads: [{ ...daemons, comment: { ...daemons.comment, author } }],
    };
  });
  restores.push(comments);
  const { control: more } = await drawThreadsWith("Show more");
  expect(threadRowIds()).toEqual([]);
  act(() => more.focus());
  await user.keyboard("{Enter}");
  await afterFrameAndTasks();
  expectHeld(more, "Show more", "Loading more threads…");

  await act(async () =>
    second.resolve({
      before: positionOf("first", 40),
      remaining: 1,
      threads: [commentThread("first", 40)],
    })
  );
  await waitFor(() => expect(threadRowIds()).toEqual(["reply:first"]));
  await afterFrameAndTasks();
  const moved = screen.getByRole<HTMLButtonElement>("button", { name: "Loading more threads…" });
  expect(moved.closest("ul")).not.toBeNull();
  expectHeld(moved, "Show more", "Loading more threads…");

  await act(async () => third.resolve({ ...NO_THREADS, threads: [commentThread("last", 20)] }));
  await waitFor(() => expect(moved.isConnected).toBe(false));
  await afterFrameAndTasks();
  expect(threadRowIds()).toEqual(["reply:first", "reply:last"]);
  expect(focusedRowId()).toBe("reply:first");
});

test("Show more pressed while a refresh is out is held from the press until its page is there, and takes no second press", async () => {
  const user = userEvent.setup();
  stubThreadsReads([]);
  const refresh = Promise.withResolvers<CommentThreadPage>();
  const older = Promise.withResolvers<CommentThreadPage>();
  const first = { before: CURSOR, remaining: 1, threads: [commentThread("newest", 59)] };
  let refreshing = false;
  const comments = spyOn(api, "listCommentThreads").mockImplementation(async (_key, query) => {
    if (query?.before !== undefined) return older.promise;
    return refreshing ? refresh.promise : first;
  });
  restores.push(comments);
  const { client, control: more } = await drawThreadsWith("Show more");
  const olderReads = () =>
    comments.mock.calls.filter(([, query]) => query?.before !== undefined).length;
  refreshing = true;
  act(() => {
    void client.invalidateQueries({ queryKey: issueCommentThreadsQuery(ISSUE.key).queryKey });
  });
  await afterFrameAndTasks();
  expect(more).not.toHaveAttribute("aria-disabled");
  act(() => more.focus());
  for (const _press of [1, 2]) {
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expectHeld(more, "Show more", "Loading more threads…");
    expect(olderReads()).toBe(0);
  }
  await act(async () => refresh.resolve(first));
  await waitFor(() => expect(olderReads()).toBe(1));
  await afterFrameAndTasks();
  expectHeld(more, "Show more", "Loading more threads…");
  await act(async () => older.resolve({ ...NO_THREADS, threads: [commentThread("oldest", 1)] }));
  await waitFor(() => expect(more.isConnected).toBe(false));
  await afterFrameAndTasks();
  expect(olderReads()).toBe(1);
  expect(focusedRowId()).toBe("reply:oldest");
});

test("Retry of a refresh that failed is held from the press until the list answers, also once an older page has loaded, and an older page's read holds Show more alone", async () => {
  const user = userEvent.setup();
  stubThreadsReads([]);
  const line = "Couldn't refresh this issue's threads.";
  const first = { before: CURSOR, remaining: 1, threads: [commentThread("newest", 59)] };
  const older = Promise.withResolvers<CommentThreadPage>();
  let answer: () => Promise<CommentThreadPage> = async () => first;
  const comments = spyOn(api, "listCommentThreads").mockImplementation(async (_key, query) =>
    query?.before === undefined ? answer() : older.promise
  );
  restores.push(comments);
  const { client, control: more } = await drawThreadsWith("Show more");
  const firstReads = () =>
    comments.mock.calls.filter(([, query]) => query?.before === undefined).length;
  answer = async () => {
    throw readOutage();
  };
  await act(() =>
    client.refetchQueries({ queryKey: issueCommentThreadsQuery(ISSUE.key).queryKey })
  );
  await screen.findByText(line);
  await pressHeld(user, more, {
    name: "Show more",
    sent: () => comments.mock.calls.filter(([, query]) => query?.before !== undefined).length,
  });
  const retry = screen.getByRole<HTMLButtonElement>("button", { name: "Retry" });
  expect(retry).not.toHaveAttribute("aria-disabled");
  const failed = firstReads();
  await act(async () => older.resolve({ ...NO_THREADS, threads: [commentThread("oldest", 1)] }));
  await waitFor(() => expect(threadRowIds()).toEqual(["reply:newest", "reply:oldest"]));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(screen.queryAllByText(line)).toHaveLength(1);
  expect(retry.isConnected).toBe(true);

  const read = Promise.withResolvers<CommentThreadPage>();
  answer = () => read.promise;
  const before = firstReads();
  expect(before).toBeGreaterThanOrEqual(failed);
  await pressHeld(user, retry, { name: "Retry", sent: () => firstReads() - before });
  expect(retry).toHaveTextContent("Retrying…");
  await act(async () => read.resolve(first));
  await waitFor(() => expect(retry.isConnected).toBe(false));
  await afterFrameAndTasks();
  expect(screen.queryByText(line)).toBeNull();
  expect(document.body).not.toHaveFocus();
});

test("Show more is held while its read waits for the network, and reads once when the network is back", async () => {
  const user = userEvent.setup();
  const page = stubLastPage();
  const { control: more } = await drawThreadsWith("Show more");
  act(() => onlineManager.setOnline(false));
  act(() => more.focus());
  for (const _press of [1, 2]) {
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expectHeld(more, "Show more", "Loading more threads…");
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
    expect(
      document.querySelector(
        '[data-inbox-row="handoff:handoff-back"] [role="img"] svg[data-kind-glyph="handoff"]'
      )
    ).not.toBeNull();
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
  const open = (id: string, entry?: IssueHandoffEntry) =>
    renderHook(() => useIssueThread(ISSUE, id, entry), within(client)).result.current;

  const fromList: IssueHandoffEntry = {
    queryKeys: [handoffsQuery(ISSUE.key).queryKey],
    row: { handoff: listed, kind: "handoff" },
  };
  expect(open(listed.id, fromList)).toEqual({
    handoff: listed,
    kind: "handoff",
  });
  expect(open(own.id)).toMatchObject({ handoff: { id: own.id }, kind: "handoff" });
  expect(open(other.id)).toEqual({ issueKey: "CORE-2", kind: "elsewhere", thread: other.id });
});

test("a refused Agents list leaves an open All row in place while its own read is out", async () => {
  const fixture = AGENT_MESSAGES[0];
  if (fixture === undefined) throw new Error("the recorded page holds no agent thread");
  const item = {
    message: {
      ...fixture.message,
      body: "The independently readable All message",
      issue_key: ISSUE.key,
    },
    replies: null,
  };
  const id = item.message.id;
  const allPage = { ...NO_THREADS, threads: [{ ...fixture, ...item }] };
  const direct = Promise.withResolvers<typeof item>();
  stubThreadsReads([]);
  stubThreadFeed();
  restores.push(
    spyOn(api, "listMessageThreads").mockImplementation(async (_key, query) => {
      if (query?.person === "none") throw absent();
      return allPage;
    }),
    spyOn(api, "getAsk").mockRejectedValue(absent()),
    spyOn(api, "getComment").mockRejectedValue(absent()),
    spyOn(api, "getHandoff").mockRejectedValue(absent()),
    spyOn(api, "getMessage").mockImplementation(() => direct.promise)
  );
  const client = appQueryClient();
  clients.push(client);
  const view = renderHook(
    ({ section }: { readonly section: "all" | "agents" }) => {
      const list = useIssueThreads(ISSUE, section, "alice");
      const listed = list.rows.find((entry) => entryRecord(entry) === id);
      return { list, opened: useIssueThread(ISSUE, id, listed) };
    },
    { ...within(client), initialProps: { section: "all" } }
  );
  try {
    await waitFor(() => expect(view.result.current.list.rows.map(entryRecord)).toContain(id));
    expect(view.result.current.opened).toMatchObject({
      kind: "row",
      row: { subject: "The independently readable All message" },
    });
    view.rerender({ section: "agents" });
    await waitFor(() => expect(view.result.current.list.partFailed).toBe(true));
    expect(view.result.current.list.rows.map(entryRecord)).not.toContain(id);
    expect(view.result.current.opened).toMatchObject({
      kind: "row",
      row: { subject: "The independently readable All message" },
    });
    await act(async () => {
      direct.resolve({ ...item, message: { ...item.message, body: "The direct message answer" } });
    });
    await waitFor(() =>
      expect(view.result.current.opened).toMatchObject({
        kind: "row",
        row: { subject: "The direct message answer" },
      })
    );
    view.rerender({ section: "all" });
    await act(async () => {
      await client.refetchQueries({
        exact: true,
        queryKey: issueMessageThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
      });
    });
    expect(view.result.current.list.rows.map(entryRecord)).toContain(id);
  } finally {
    direct.resolve(item);
  }
});

test("a refused source hides an open legacy row and cache writes cannot replace a refused item", async () => {
  const fixture = AGENT_MESSAGES[0];
  if (fixture === undefined) throw new Error("the recorded page holds no agent thread");
  const item = {
    message: { ...fixture.message, body: "The former Agents message", issue_key: ISSUE.key },
    replies: null,
  };
  const id = item.message.id;
  const agentPage = { ...NO_THREADS, threads: [{ ...fixture, ...item }] };
  const direct = Promise.withResolvers<typeof item>();
  const getMessage = spyOn(api, "getMessage").mockImplementation(() => direct.promise);
  stubThreadsReads([]);
  stubThreadFeed();
  const listMessages = spyOn(api, "listMessageThreads").mockImplementation(async (_key, query) =>
    query?.person === "none" ? agentPage : NO_THREADS
  );
  restores.push(
    getMessage,
    listMessages,
    spyOn(api, "getAsk").mockRejectedValue(absent()),
    spyOn(api, "getComment").mockRejectedValue(absent()),
    spyOn(api, "getHandoff").mockRejectedValue(absent())
  );
  const client = appQueryClient();
  clients.push(client);
  const view = renderHook(
    ({ record, section }: { readonly record?: string; readonly section: "agents" | "all" }) => {
      const list = useIssueThreads(ISSUE, section, "alice");
      const listed = list.rows.find((entry) => entryRecord(entry) === record);
      return { list, opened: useIssueThread(ISSUE, record, listed) };
    },
    { ...within(client), initialProps: { section: "agents" } }
  );
  const source = issueMessageThreadsQuery(ISSUE.key, { person: "none" }).queryKey;
  const itemKey = messageQuery(ISSUE.key, id).queryKey;
  try {
    await waitFor(() => expect(view.result.current.list.rows.map(entryRecord)).toContain(id));
    view.rerender({ record: id, section: "agents" });
    expect(view.result.current.opened).toMatchObject({
      kind: "row",
      row: { subject: "The former Agents message" },
    });
    expect(getMessage).not.toHaveBeenCalled();

    const noAnswer = new ApiError(429, { error: "rate limited" }, 0);
    listMessages.mockRejectedValue(noAnswer);
    await act(async () => {
      await client.refetchQueries({ exact: true, queryKey: source });
    });
    expect(client.getQueryState(source)?.error).toBe(noAnswer);
    expect(view.result.current.list.rows.map(entryRecord)).toContain(id);
    expect(view.result.current.opened).toMatchObject({
      kind: "row",
      row: { subject: "The former Agents message" },
    });

    listMessages.mockImplementation(async (_key, query) => {
      if (query?.person === "none") throw absent();
      return NO_THREADS;
    });
    await act(async () => {
      await client.refetchQueries({ exact: true, queryKey: source });
    });
    await waitFor(() => expect(view.result.current.list.partFailed).toBe(true));
    expect(view.result.current.list.rows.map(entryRecord)).not.toContain(id);
    expect(view.result.current.opened?.kind).toBe("opening");
    await waitFor(() => expect(getMessage).toHaveBeenCalledWith(ISSUE.key, id));
    await act(async () => direct.reject(absent()));
    await waitFor(() => expect(view.result.current.opened?.kind).toBe("missing"));

    view.rerender({ section: "agents" });
    act(() => {
      client.setQueryData(source, page(agentPage.threads, false));
      client.setQueryData(itemKey, item);
    });
    getMessage.mockRejectedValue(absent());
    view.rerender({ record: id, section: "agents" });
    expect(view.result.current.opened?.kind).toBe("missing");
    expect(view.result.current.list.rows.map(entryRecord)).not.toContain(id);
    view.rerender({ record: id, section: "all" });
    await waitFor(() =>
      expect(view.result.current.list.rows.map(entryRecord)).toContain("only-comment")
    );
    expect(view.result.current.opened?.kind).toBe("missing");

    const fresh = { ...item, message: { ...item.message, body: "The freshly authorized message" } };
    getMessage.mockResolvedValue(fresh);
    await act(async () => {
      await client.fetchQuery({ ...messageQuery(ISSUE.key, id), staleTime: 0 });
    });
    await waitFor(() =>
      expect(view.result.current.opened).toMatchObject({
        kind: "row",
        row: { subject: "The freshly authorized message" },
      })
    );
  } finally {
    direct.resolve(item);
  }
});

test("a refreshed Threads row waits for its own refused message to answer", async () => {
  const fixture = AGENT_MESSAGES[0];
  if (fixture === undefined) throw new Error("the recorded page holds no agent thread");
  const item = {
    message: {
      ...fixture.message,
      body: "An agent can describe the rehearsal",
      issue_key: ISSUE.key,
    },
    replies: null,
  };
  const id = item.message.id;
  const held = Promise.withResolvers<typeof item>();
  const denied = absent();
  const getMessage = spyOn(api, "getMessage").mockRejectedValue(denied);
  const list = spyOn(api, "listMessageThreads").mockImplementation(async (_key, query) =>
    query?.person === "none" ? { ...NO_THREADS, threads: [{ ...fixture, ...item }] } : NO_THREADS
  );
  restores.push(getMessage, list);
  stubThreadsReads([]);
  stubThreadFeed();
  const client = appQueryClient();
  clients.push(client);
  const view = renderHook(() => useIssueThreads(ISSUE, "agents", "alice"), within(client));
  const includesRow = () => view.result.current.rows.some((entry) => entryRecord(entry) === id);
  await waitFor(() => expect(includesRow()).toBe(true));
  const detail = messageQuery(ISSUE.key, id);
  const source = issueMessageThreadsQuery(ISSUE.key, { person: "none" }).queryKey;
  try {
    await act(async () => {
      const error = await client.fetchQuery({ ...detail, retry: false }).catch((error) => error);
      expect(error).toBe(denied);
    });
    await waitFor(() => expect(includesRow()).toBe(false));
    getMessage.mockImplementation(() => held.promise);
    await act(async () => {
      await client.refetchQueries({ exact: true, queryKey: source });
    });
    await waitFor(() => expect(getMessage).toHaveBeenCalledTimes(2));
    expect(includesRow()).toBe(false);
    await act(async () => held.resolve(item));
    await waitFor(() => expect(includesRow()).toBe(true));
  } finally {
    held.resolve(item);
  }
});

test("a warm detail stays hidden after its Agents list refuses even if an earlier read lands", async () => {
  const fixture = AGENT_MESSAGES[0];
  if (fixture === undefined) throw new Error("the recorded page holds no agent thread");
  const detail = (body: string) => ({
    message: { ...fixture.message, body, issue_key: ISSUE.key },
    replies: null,
  });
  const warm = detail("The earlier direct answer");
  const listed = detail("The answer from the Agents list");
  const late = detail("The direct answer that started before the refusal");
  const id = listed.message.id;
  const direct = messageQuery(ISSUE.key, id);
  const source = issueMessageThreadsQuery(ISSUE.key, { person: "none" }).queryKey;
  const pending = Promise.withResolvers<typeof late>();
  const started = Promise.withResolvers<void>();
  stubThreadsReads([]);
  stubThreadFeed();
  const listMessages = spyOn(api, "listMessageThreads").mockImplementation(async (_key, query) =>
    query?.person === "none" ? { ...NO_THREADS, threads: [{ ...fixture, ...listed }] } : NO_THREADS
  );
  const getMessage = spyOn(api, "getMessage").mockResolvedValue(warm);
  restores.push(
    getMessage,
    listMessages,
    spyOn(api, "getAsk").mockRejectedValue(absent()),
    spyOn(api, "getComment").mockRejectedValue(absent()),
    spyOn(api, "getHandoff").mockRejectedValue(absent())
  );
  const client = appQueryClient();
  clients.push(client);
  const view = renderHook(
    ({ record, section }: { readonly record?: string; readonly section: "agents" | "all" }) => {
      const list = useIssueThreads(ISSUE, section, "alice");
      const listed = list.rows.find((entry) => entryRecord(entry) === record);
      return { list, opened: useIssueThread(ISSUE, record, listed) };
    },
    { ...within(client), initialProps: { record: id, section: "all" } }
  );
  try {
    await waitFor(() =>
      expect(view.result.current.opened).toMatchObject({
        kind: "row",
        row: { subject: "The earlier direct answer" },
      })
    );
    view.rerender({ section: "agents" });
    await waitFor(() => expect(view.result.current.list.rows.map(entryRecord)).toContain(id));
    view.rerender({ record: id, section: "agents" });
    expect(view.result.current.opened).toMatchObject({
      kind: "row",
      row: { subject: "The answer from the Agents list" },
    });

    getMessage.mockImplementation(() => {
      started.resolve();
      return pending.promise;
    });
    let earlier: Promise<unknown> | undefined;
    await act(async () => {
      earlier = client.fetchQuery({ ...direct, staleTime: 0 });
      await started.promise;
    });
    listMessages.mockRejectedValue(refused());
    await act(async () => {
      await client.refetchQueries({ exact: true, queryKey: source });
    });
    await waitFor(() => expect(view.result.current.list.partFailed).toBe(true));
    expect(view.result.current.list.rows.map(entryRecord)).not.toContain(id);
    expect(view.result.current.opened?.kind).toBe("opening");

    await act(async () => {
      pending.resolve(late);
      await earlier;
    });
    await afterFrameAndTasks();
    expect(client.getQueryData<typeof late>(direct.queryKey)).toEqual(late);
    expect(view.result.current.opened?.kind).toBe("opening");
    getMessage.mockResolvedValue({ ...late });
    await act(async () => {
      await client.fetchQuery({ ...direct, staleTime: 0 });
    });
    await waitFor(() =>
      expect(view.result.current.opened).toMatchObject({
        kind: "row",
        row: { subject: "The direct answer that started before the refusal" },
      })
    );
    expect(view.result.current.list.rows.map(entryRecord)).not.toContain(id);
  } finally {
    pending.resolve(late);
  }
});

test("an unselected Agents message stays hidden after its list refuses", async () => {
  const fixture = AGENT_MESSAGES[0];
  if (fixture === undefined) throw new Error("the recorded page holds no agent thread");
  const detail = (id: string, body: string) => ({
    message: { ...fixture.message, body, id, in_reply_to: null, issue_key: ISSUE.key },
    replies: null,
  });
  const warm = detail("00000000-0000-4000-8000-00000000000b", "The earlier answer for B");
  const allowed = detail("00000000-0000-4000-8000-00000000000c", "The readable answer for C");
  const fresh = detail(warm.message.id, "The freshly authorized answer for B");
  const listed = {
    ...NO_THREADS,
    threads: [
      { ...fixture, message: { ...fixture.message, issue_key: ISSUE.key } },
      { ...fixture, ...warm },
    ],
  };
  const pending = Promise.withResolvers<void>();
  const source = issueMessageThreadsQuery(ISSUE.key, { person: "none" }).queryKey;
  const target = messageQuery(ISSUE.key, warm.message.id);
  const unavailable = new ApiError(503, { error: "unavailable" }, 0);
  let denied = false;
  let recovered = false;
  stubThreadsReads([]);
  stubThreadFeed();
  restores.push(
    spyOn(api, "listMessageThreads").mockImplementation(async (_key, query) => {
      if (query?.person !== "none") return NO_THREADS;
      if (denied) throw new ApiError(403, { error: "unreadable" });
      return listed;
    }),
    spyOn(api, "getMessage").mockImplementation(async (_key, id) => {
      if (id === allowed.message.id) {
        if (denied) throw unavailable;
        return allowed;
      }
      if (id !== warm.message.id) throw absent();
      if (recovered) return fresh;
      if (!denied) return warm;
      await pending.promise;
      throw unavailable;
    }),
    spyOn(api, "getAsk").mockRejectedValue(absent()),
    spyOn(api, "getComment").mockRejectedValue(absent()),
    spyOn(api, "getHandoff").mockRejectedValue(absent())
  );
  const client = appQueryClient();
  clients.push(client);
  const view = renderHook(
    ({ record }: { readonly record?: string }) => {
      const list = useIssueThreads(ISSUE, "agents", "alice");
      const listed = list.rows.find((entry) => entryRecord(entry) === record);
      return { list, opened: useIssueThread(ISSUE, record, listed) };
    },
    { ...within(client), initialProps: {} }
  );
  try {
    await act(async () => {
      await client.fetchQuery(target);
      await client.fetchQuery(messageQuery(ISSUE.key, allowed.message.id));
    });
    await waitFor(() =>
      expect(view.result.current.list.rows.map(entryRecord)).toEqual(
        expect.arrayContaining([fixture.message.id, warm.message.id])
      )
    );
    view.rerender({ record: fixture.message.id });
    expect(view.result.current.opened?.kind).toBe("row");
    denied = true;
    await act(async () => {
      await client.refetchQueries({ exact: true, queryKey: source });
    });
    await waitFor(() => expect(view.result.current.list.partFailed).toBe(true));
    expect(view.result.current.list.rows.map(entryRecord)).not.toContain(warm.message.id);

    let reread: Promise<unknown> | undefined;
    await act(async () => {
      reread = client
        .fetchQuery({ ...target, retry: false, staleTime: 0 })
        .catch((error: unknown) => error);
    });
    view.rerender({ record: warm.message.id });
    await afterFrameAndTasks();
    expect(view.result.current.opened?.kind).toBe("opening");

    await act(async () => {
      pending.resolve();
      expect(await reread).toBe(unavailable);
    });
    await waitFor(() => expect(view.result.current.opened?.kind).toBe("failed"));
    view.rerender({ record: allowed.message.id });
    await waitFor(() =>
      expect(view.result.current.opened).toMatchObject({
        kind: "row",
        row: { subject: "The readable answer for C" },
      })
    );

    act(() => {
      client.removeQueries({ exact: true, queryKey: source });
      client.setQueryData(source, page([], false));
    });
    expect(client.getQueryData<InfiniteData<MessageThreadPage, string | null>>(source)).toEqual(
      page([], false)
    );
    expect(client.getQueryData(target.queryKey)).toMatchObject(warm);
    view.rerender({ record: warm.message.id });
    await afterFrameAndTasks();
    expect(view.result.current.opened?.kind).not.toBe("row");
    recovered = true;
    await act(async () => {
      await client.cancelQueries({ exact: true, queryKey: target.queryKey });
      await client.fetchQuery({ ...target, staleTime: 0 });
    });
    await waitFor(() =>
      expect(view.result.current.opened).toMatchObject({
        kind: "row",
        row: { subject: "The freshly authorized answer for B" },
      })
    );
  } finally {
    pending.resolve();
  }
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

test("a read with no press that fails, after a refetch pushed the last row onto the next page, keeps every row, tries no more by itself, and Show more loads the page", async () => {
  const next = spyOn(api, "listCommentThreads").mockRejectedValue(readOutage());
  try {
    const client = seededClient({ comments: [commentThread("c-4", 4), commentThread("c-3", 3)] });
    readSeeds(client);
    drawThreads(client);
    const kept = await rowDrawn("reply:c-3");
    await act(async () => {
      client.setQueryData(
        issueCommentThreadsQuery(ISSUE.key).queryKey,
        page([commentThread("c-5", 5), commentThread("c-4", 4)], true)
      );
    });
    const line = await screen.findByText("Could not load more threads.");
    expect(line.getAttribute("role")).toBe("alert");
    const tried = next.mock.calls.length;
    expect(next.mock.calls.map(([, input]) => input?.before)).toEqual(
      Array.from({ length: tried }, () => CURSOR)
    );
    await rowDrawn("reply:c-5");
    expect(await rowDrawn("reply:c-3"), "the row pushed past stays").toBe(kept);
    await act(async () => {
      const waited = Promise.withResolvers<void>();
      setTimeout(waited.resolve, 50);
      await waited.promise;
    });
    expect(next.mock.calls.length, "the failed read is not tried again by itself").toBe(tried);

    next.mockResolvedValue({ before: null, remaining: 0, threads: [commentThread("c-3", 3)] });
    act(() => screen.getByRole("button", { name: /^Show more/u }).click());
    await waitFor(() => expect(screen.queryByText("Could not load more threads.")).toBeNull());
    expect(next.mock.calls.length).toBe(tried + 1);
    expect(
      [...document.querySelectorAll("[data-issue-threads-list] [data-inbox-row]")].map((row) =>
        row.getAttribute("data-inbox-row")
      )
    ).toEqual(["reply:c-5", "reply:c-4", "reply:c-3"]);
  } finally {
    next.mockRestore();
  }
});

test("Show more pressed while a refresh of the list is in flight keeps the refresh: the thread it brings shows, and the next page loads after it", async () => {
  const refreshed = Promise.withResolvers<CommentThreadPage>();
  const reads = spyOn(api, "listCommentThreads").mockImplementation(async (_key, input) =>
    input?.before === undefined
      ? refreshed.promise
      : { before: null, remaining: 0, threads: [commentThread("c-2", 2)] }
  );
  try {
    const client = seededClient({
      comments: [commentThread("c-4", 4), commentThread("c-3", 3)],
      more: true,
    });
    readSeeds(client);
    drawThreads(client);
    await rowDrawn("reply:c-3");
    act(() => {
      void client.invalidateQueries({ queryKey: issueCommentThreadsQuery(ISSUE.key).queryKey });
    });
    await waitFor(() => expect(reads).toHaveBeenCalledTimes(1));
    act(() => screen.getByRole("button", { name: /^Show more/u }).click());
    await act(async () => {
      refreshed.resolve({
        before: CURSOR,
        remaining: 10,
        threads: [commentThread("c-5", 5), commentThread("c-4", 4)],
      });
    });
    expect(await rowDrawn("reply:c-5"), "the refresh's new thread shows").toBeTruthy();
    await rowDrawn("reply:c-2");
    expect(reads.mock.calls.map(([, input]) => input?.before ?? "first")).toEqual([
      "first",
      CURSOR,
    ]);
  } finally {
    reads.mockRestore();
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

  expect(list.current.rows.map(entryRecord)).toEqual(["c-5", "c-4"]);
  act(() => list.current.more?.());
  expect(list.current.rows.map(entryRecord)).toEqual(["c-5", "c-4", "c-3"]);
  expect(list.current.rows[0]).toBe(drawn[0]);
  expect(list.current.rows[1]).toBe(drawn[1]);
});

test("the list draws 20 threads and names no count while an older page is unread, reads no older page before a press, a new thread at the top moves no drawn row out, and a press draws the next threads below the drawn ones", async () => {
  const older = spyOn(api, "listCommentThreads").mockResolvedValue({
    before: null,
    remaining: 0,
    threads: Array.from({ length: 10 }, (_, index) => commentThread(`old-${index}`, 30 - index)),
  });
  try {
    const first = Array.from({ length: 25 }, (_, index) => commentThread(`c-${index}`, 59 - index));
    const client = seededClient({ comments: first, more: true });
    const list = hookOf("all", client);
    expect(list.current.rows.map(entryRecord)).toEqual(
      Array.from({ length: 20 }, (_, index) => `c-${index}`)
    );
    expect(list.current.left, "a count while an older page is unread").toBeUndefined();

    await act(async () => {
      client.setQueryData(
        issueCommentThreadsQuery(ISSUE.key).queryKey,
        page([commentThread("live", 60), ...first], true)
      );
    });
    const drawn = list.current.rows;
    expect(drawn.map(entryRecord)).toEqual([
      "live",
      ...Array.from({ length: 20 }, (_, index) => `c-${index}`),
    ]);
    expect(list.current.left).toBeUndefined();
    expect(older).not.toHaveBeenCalled();

    await act(async () => list.current.more?.());
    await waitFor(() => expect(list.current.rows).toHaveLength(36));
    expect(older).toHaveBeenCalledTimes(1);
    expect(list.current.rows.slice(0, 21)).toEqual([...drawn]);
    for (const [index, entry] of drawn.entries()) expect(list.current.rows[index]).toBe(entry);
    expect(list.current.left).toBe(0);
    expect(list.current.more).toBeUndefined();
  } finally {
    older.mockRestore();
  }
});

test("while an older page is unread Show more names no count, since the server counts threads the daemon started that the tab leaves out, and a press draws the threads the page holds", async () => {
  const daemon = (index: number) => {
    const thread = commentThread(`daemon-${index}`, 10 - index);
    return {
      ...thread,
      comment: {
        ...thread.comment,
        author: { id: "legion-daemon:CORE", kind: "session" as const },
      },
    };
  };
  const older = spyOn(api, "listCommentThreads").mockResolvedValue({
    before: null,
    remaining: 0,
    threads: [
      commentThread("old-0", 10),
      daemon(1),
      commentThread("old-2", 8),
      commentThread("old-3", 7),
      commentThread("old-4", 6),
    ],
  });
  try {
    const client = seededClient({});
    client.setQueryData(issueCommentThreadsQuery(ISSUE.key).queryKey, {
      pageParams: [null],
      pages: [
        {
          before: CURSOR,
          remaining: 5,
          threads: Array.from({ length: 20 }, (_, index) =>
            commentThread(`c-${index}`, 59 - index)
          ),
        },
      ],
    });
    const list = hookOf("all", client);
    expect(list.current.rows).toHaveLength(20);
    expect(
      list.current.left,
      "a count of the server's 5, of which the tab draws 4"
    ).toBeUndefined();
    expect(list.current.more).toBeFunction();

    await act(async () => list.current.more?.());
    await waitFor(() => expect(older).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(list.current.loadingMore).toBe(false));
    expect(list.current.rows).toHaveLength(24);
    expect(list.current.left).toBe(0);
    expect(list.current.more).toBeUndefined();
  } finally {
    older.mockRestore();
  }
});

test("with every page read, Show more counts the threads left to draw", () => {
  const client = seededClient({
    comments: Array.from({ length: 25 }, (_, index) => commentThread(`c-${index}`, 59 - index)),
  });
  const list = hookOf("all", client).current;
  expect(list.rows).toHaveLength(20);
  expect(list.left).toBe(5);
  render(
    <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1`]}>
      <QueryClientProvider client={client}>
        <ThreadsTab issueKey={ISSUE.key} record={undefined} title={ISSUE.title} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  expect(screen.getByRole("button", { name: "Show more (5 left)" })).toBeTruthy();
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
    expect(list.current.rows.map(entryRecord)).toEqual(["new", "t-9", "t-1"]);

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
      expect(list.current.rows.map(entryRecord)).toEqual(["newer", "new", "t-9", "t-1"])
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

test("the open thread a complete refetch leaves out stays in the list, Closed as it was, until a read returns it, the reader closes it or the section changes", () => {
  const plain = commentThread("c-3", 3);
  const resolved = { ...plain, comment: { ...plain.comment, resolved: true } };
  const key = issueCommentThreadsQuery(ISSUE.key).queryKey;
  const client = seededClient({ comments: [commentThread("c-4", 4), resolved] });
  type Props = { readonly open: string | undefined; readonly section: "agents" | "all" };
  const { rerender, result: list } = renderHook(
    ({ open, section }: Props) => useIssueThreads(ISSUE, section, "alice", open),
    { ...within(client), initialProps: { open: "c-3", section: "all" } as Props }
  );
  expect(list.current.rows.map(entryRecord)).toContain("c-3");

  act(() => client.setQueryData(key, page([commentThread("c-4", 4)], false)));
  expect(list.current.rows.map(entryRecord), "while no read holds the open thread").toContain(
    "c-3"
  );
  expect(list.current.closed.has("c-3"), "the open thread's state while no read holds it").toBe(
    true
  );
  act(() =>
    client.setQueryData(key, page([commentThread("c-3", 6), commentThread("c-4", 4)], false))
  );
  expect(list.current.rows.map(entryRecord), "once a read returns it").toEqual(["c-3", "c-4"]);
  expect(list.current.closed.has("c-3"), "its state as the read returns it").toBe(false);

  act(() => client.setQueryData(key, page([commentThread("c-4", 4)], false)));
  rerender({ open: undefined, section: "all" });
  expect(list.current.rows.map(entryRecord), "once the reader closes it").toEqual(["c-4"]);

  act(() => client.setQueryData(key, page([commentThread("c-4", 4), resolved], false)));
  rerender({ open: "c-3", section: "all" });
  rerender({ open: "c-3", section: "agents" });
  expect(list.current.rows.map(entryRecord), "in another section").not.toContain("c-3");
});

type OpenKind = "ask" | "comment" | "message";

const OPEN_AT = "2026-11-26T12:05:00.000Z";

function openThreadPages(kind: OpenKind, held: boolean) {
  const comments = held ? [commentThread("open", 5), commentThread("c-4", 4)] : [];
  const read = askBody as unknown as AskRead;
  const message = MESSAGES_IN[0];
  if (message === undefined) throw new Error("the recorded page holds no message thread");
  return {
    asks:
      kind === "ask" && held
        ? [
            {
              ...read.ask,
              approval: undefined,
              block_artifact: undefined,
              id: "open",
              issue_key: ISSUE.key,
              last_activity_at: OPEN_AT,
              last_reply: null,
              thread: { ...read, replies: [] },
            },
          ]
        : [],
    comments: kind === "comment" ? comments : [commentThread("c-4", 4)],
    messages:
      kind === "message" && held
        ? [{ ...message, last_activity_at: OPEN_AT, message: { ...message.message, id: "open" } }]
        : [],
  };
}

function setOpenThreadPages(client: QueryClient, kind: OpenKind, held: boolean): void {
  const pages = openThreadPages(kind, held);
  client.setQueryData(issueCommentThreadsQuery(ISSUE.key).queryKey, page(pages.comments, false));
  client.setQueryData(
    issueMessageThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
    page(pages.messages, false)
  );
  client.setQueryData(issueAskThreadsQuery(ISSUE.key).queryKey, page(pages.asks, false));
}

function openThreadClient(kind: OpenKind): QueryClient {
  const client = seededClient({});
  setOpenThreadPages(client, kind, true);
  client.setQueryData(issueQuery(ISSUE.key).queryKey, {
    closed_at: null,
    key: ISSUE.key,
    title: ISSUE.title,
  } as unknown as IssueDetails);
  const comment = commentBody as unknown as CommentRead;
  client.setQueryData(commentQuery("open").queryKey, {
    ...comment,
    comment: { ...comment.comment, id: "open", issue_key: ISSUE.key },
  });
  const message = messageRootBody as unknown as MessageRead;
  client.setQueryData(messageQuery(ISSUE.key, "open").queryKey, {
    ...message,
    message: { ...message.message, id: "open", issue_key: ISSUE.key },
  });
  const ask = askBody as unknown as AskRead;
  client.setQueryData(askThreadQuery("open").queryKey, {
    ...ask,
    ask: { ...ask.ask, id: "open", issue_key: ISSUE.key },
  });
  return client;
}

// SLOW(>=2s): it draws the Inbox's pane of a comment, a message and an ask thread.
test.each(["comment", "message", "ask"] as const)(
  "an open %s thread that a complete refetch leaves out keeps its row and its pane, with the words and the focus in its box, until a read returns it",
  async (kind) => {
    const width = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
    Object.defineProperty(HTMLElement.prototype, "clientWidth", {
      configurable: true,
      get(this: HTMLElement) {
        return this.hasAttribute("data-issue-threads") ? 1_440 : (width?.get?.call(this) ?? 0);
      },
    });
    const held = Promise.withResolvers<never>();
    const byId = [
      spyOn(api, "getAsk").mockReturnValue(held.promise),
      spyOn(api, "getComment").mockReturnValue(held.promise),
      spyOn(api, "getMessage").mockReturnValue(held.promise),
      spyOn(api, "getHandoff").mockReturnValue(held.promise),
    ];
    try {
      const user = userEvent.setup();
      const client = openThreadClient(kind);
      render(
        <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads/open?threads=1`]}>
          <QueryClientProvider client={client}>
            <ThreadsTab issueKey={ISSUE.key} record="open" title={ISSUE.title} />
          </QueryClientProvider>
        </MemoryRouter>
      );
      const rowId = kind === "ask" ? "open" : "reply:open";
      const row = await rowDrawn(rowId);
      const box = await screen.findByRole<HTMLTextAreaElement>("textbox", {
        name: kind === "ask" ? "Your answer" : "Reply",
      });
      await user.click(box);
      await user.type(box, "Keep these words");
      expect(document.activeElement).toBe(box);

      act(() => setOpenThreadPages(client, kind, false));
      await act(async () => {
        await Promise.resolve();
      });
      expect(
        screen.queryByText("Opening the thread…"),
        "the pane while no read holds it"
      ).toBeNull();
      expect(
        { box: box.isConnected, focused: document.activeElement === box, row: row.isConnected },
        "while no read holds the open thread"
      ).toEqual({ box: true, focused: true, row: true });
      expect(box.value).toBe("Keep these words");

      act(() => setOpenThreadPages(client, kind, true));
      expect(await rowDrawn(rowId), "the row once a read returns the thread").toBe(row);
      await user.type(box, " and more");
      expect(box.value).toBe("Keep these words and more");
      expect(document.activeElement).toBe(box);
    } finally {
      for (const spy of byId) spy.mockRestore();
      if (width !== undefined) Object.defineProperty(HTMLElement.prototype, "clientWidth", width);
    }
  }
);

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
    showMore();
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
  showMore();
}

function showMore(): void {
  const more = screen.getByRole("button", { name: /^Show more/u });
  act(() => more.click());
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
    showMore();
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

function writtenBy(
  seq: number,
  entry: string,
  actor: DispatchEvent["actor"] = { id: "bob", kind: "user" }
): DispatchEvent {
  return {
    ...issueEvent(seq, "2026-11-26T12:05:00Z"),
    actor,
    payload: { id: entry },
  } as DispatchEvent;
}

function othersThread(id: string, minute: number, replies: readonly string[]) {
  const thread = commentThread(id, minute);
  const author = { id: "bob", kind: "user" as const };
  return {
    ...thread,
    comment: { ...thread.comment, author },
    replies: replies.map((reply) => ({ ...thread.comment, author, id: reply, reply_to: id })),
  };
}

test("All marks a thread the reader is not in from the issue's read mark: the events past it in that thread's entries that others wrote, and only on its list row", () => {
  const theirs = othersThread("theirs", 5, ["theirs-1", "theirs-2"]);
  const joined = othersThread("joined", 4, []);
  const read = othersThread("read", 3, []);
  const session = { id: "session-1", kind: "session" as const };
  const client = seededClient({
    comments: [theirs, joined, read],
    events: [
      writtenBy(9, "joined"),
      writtenBy(8, "theirs-2", { id: "alice", kind: "user" }),
      writtenBy(7, "theirs-1", session),
      writtenBy(6, "elsewhere"),
      writtenBy(5, "theirs"),
      writtenBy(3, "read"),
    ],
    replies: [
      {
        ...issueThreadRow(ISSUE, {
          kind: "comment",
          row: { comment: joined.comment, last_activity_at: joined.last_activity_at, replies: [] },
        }),
        unread: false,
        unread_count: 0,
      },
    ],
  });
  client.setQueryData(userStateQuery().queryKey, { [ISSUE.key]: issueState(4) });

  const list = hookOf("all", client).current;

  const marks = list.rows.map((entry) =>
    "thread" in entry && entry.thread !== undefined && entry.row.kind === "thread"
      ? [entry.thread.thread_id, entry.row.thread.unread, entry.row.thread.unread_count]
      : []
  );
  expect(marks, "the list rows' marks").toEqual([
    ["theirs", true, 2],
    ["joined", false, 0],
    ["read", false, 0],
  ]);
  const opened = list.rows.flatMap((entry) =>
    "thread" in entry && entry.thread !== undefined ? [entry.thread.unread] : []
  );
  expect(opened, "the records the pane opens carry no mark").toEqual([false, false, false]);
});

test("All marks no thread from the issue's events while the reader's own replies are unread or hold more threads than they list", () => {
  const seed = {
    comments: [othersThread("theirs", 5, [])],
    events: [writtenBy(5, "theirs")],
  };
  const marksOf = (client: QueryClient) =>
    hookOf("all", client).current.rows.map((entry) =>
      entry.row.kind === "thread" ? entry.row.thread.unread : undefined
    );
  const whole = seededClient(seed);
  expect(marksOf(whole), "a whole set of the reader's replies").toEqual([true]);

  const longer = seededClient(seed);
  longer.setQueryData(myRepliesOwnerQuery({ issue: ISSUE.key }).queryKey, {
    as_of: "2026-11-26T12:00:00Z",
    limit: 200,
    offset: 0,
    rows: [],
    total: 201,
  });
  expect(marksOf(longer), "a set that lists fewer threads than it holds").toEqual([false]);

  const pending = spyOn(api, "listMyReplies").mockReturnValue(new Promise(() => {}));
  try {
    const unread = seededClient(seed);
    unread.removeQueries({ queryKey: myRepliesOwnerQuery({ issue: ISSUE.key }).queryKey });
    expect(marksOf(unread), "a set not yet read").toEqual([false]);
  } finally {
    pending.mockRestore();
  }
});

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

function othersAsk(id: string, minute: number) {
  const read = askBody as unknown as AskRead;
  const author = { id: "bob", kind: "user" as const };
  return {
    ...read.ask,
    approval: undefined,
    author,
    block_artifact: undefined,
    id,
    issue_key: ISSUE.key,
    last_activity_at: new Date(Date.UTC(2026, 10, 26, 12, minute)).toISOString(),
    last_reply: null,
    thread: { ...read, replies: [] },
  };
}

test("All draws the issue read mark's unread dot on an ask row as on a thread row, with the same words, and the records the pane opens carry no mark", async () => {
  const client = seededClient({
    comments: [othersThread("theirs", 5, [])],
    events: [writtenBy(9, "their-ask"), writtenBy(8, "theirs"), writtenBy(3, "read-ask")],
  });
  client.setQueryData(
    issueAskThreadsQuery(ISSUE.key).queryKey,
    page([othersAsk("their-ask", 6), othersAsk("read-ask", 4)], false)
  );
  client.setQueryData(userStateQuery().queryKey, { [ISSUE.key]: issueState(4) });
  client.setQueryData(["events", ISSUE.key, "unread-boundary", 4], []);

  const opened = hookOf("all", client).current.rows.flatMap((entry) =>
    entry.thread === undefined ? [] : [[entry.thread.thread_id, entry.thread.unread]]
  );
  expect(opened, "the records the pane opens carry no mark").toEqual([
    ["their-ask", false],
    ["theirs", false],
    ["read-ask", false],
  ]);

  drawThreads(client);
  const dot = (row: HTMLElement) => inside(row).queryByRole("img", { name: "Unread" });
  expect(dot(await rowDrawn("reply:theirs")), "the thread row's dot").not.toBeNull();
  expect(dot(await rowDrawn("their-ask")), "the ask row's dot").not.toBeNull();
  expect(dot(await rowDrawn("read-ask")), "an ask read through the mark").toBeNull();
  const words = (row: HTMLElement) => dot(row)?.outerHTML;
  expect(words(await rowDrawn("their-ask"))).toBe(words(await rowDrawn("reply:theirs")));
});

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
  const refresh = spyOn(api, "listCommentThreads").mockRejectedValue(readOutage());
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

test("a refresh of the cached list that fails keeps every row, says so with Retry, and Retry reads the list again and clears the line", async () => {
  const comments = [commentThread("c-5", 5), commentThread("c-4", 4)];
  const refresh = spyOn(api, "listCommentThreads").mockRejectedValue(readOutage());
  try {
    const client = seededClient({ comments });
    readSeeds(client);
    drawThreads(client);
    const newest = await rowDrawn("reply:c-5");
    expect(screen.queryByRole("alert")).toBeNull();
    const key = issueCommentThreadsQuery(ISSUE.key).queryKey;
    await act(() => client.invalidateQueries({ queryKey: key }));
    await waitFor(() => expect(client.getQueryState(key)?.status).toBe("error"));
    const line = await screen.findByRole("alert");
    expect(line.textContent).toContain("Couldn't refresh this issue's threads.");
    expect(await rowDrawn("reply:c-5")).toBe(newest);
    await rowDrawn("reply:c-4");

    refresh.mockResolvedValue({
      before: null,
      remaining: 0,
      threads: [commentThread("c-6", 6), ...comments],
    });
    act(() => inside(line).getByRole("button", { name: "Retry" }).click());
    await rowDrawn("reply:c-6");
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(await rowDrawn("reply:c-5")).toBe(newest);
  } finally {
    refresh.mockRestore();
  }
});

test("a refresh that fails while Show more waits keeps its line, Retry and no read mark after the older page loads, until a read of the first page answers", async () => {
  const viewport = installIntersectionObserver();
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState(input.last_read_seq ?? 0)
  );
  const refreshed = Promise.withResolvers<CommentThreadPage>();
  let first = () => refreshed.promise;
  const reads = spyOn(api, "listCommentThreads").mockImplementation(async (_key, input) =>
    input?.before === undefined
      ? first()
      : { before: null, remaining: 0, threads: [commentThread("c-2", 2)] }
  );
  try {
    const client = seededClient({
      comments: [commentThread("c-4", 4), commentThread("c-3", 3)],
      more: true,
    });
    readSeeds(client);
    drawThreads(client);
    const newest = await rowDrawn("reply:c-4");
    const key = issueCommentThreadsQuery(ISSUE.key).queryKey;
    act(() => {
      void client.invalidateQueries({ queryKey: key });
    });
    await waitFor(() => expect(reads).toHaveBeenCalledTimes(1));
    act(() => screen.getByRole("button", { name: /^Show more/u }).click());
    await act(async () => refreshed.reject(readOutage()));
    await rowDrawn("reply:c-2");
    const asked = reads.mock.calls.map(([, input]) => input?.before ?? "first");
    expect(asked.at(-1), "the waiting press read the older page").toBe(CURSOR);
    expect(asked.filter((before) => before === CURSOR)).toHaveLength(1);
    await waitFor(() => expect(client.getQueryState(key)?.status).toBe("success"));
    const line = await screen.findByRole("alert");
    expect(line.textContent, "the older page took the failure line away").toContain(
      "Couldn't refresh this issue's threads."
    );
    const older = await rowDrawn("reply:c-3");
    expect(watchers(viewport, newest), "the stale newest row is watched for the read mark").toBe(
      watchers(viewport, older)
    );
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, newest, { height: 120 });
      await jump(1_000);
    } finally {
      realClock();
    }
    expect(putIssueState).not.toHaveBeenCalled();

    first = async () => ({
      before: CURSOR,
      remaining: 1,
      threads: [commentThread("c-5", 5), commentThread("c-4", 4), commentThread("c-3", 3)],
    });
    act(() => inside(line).getByRole("button", { name: "Retry" }).click());
    const fresh = await rowDrawn("reply:c-5");
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    await waitFor(() => expect(watchers(viewport, fresh)).toBe(watchers(viewport, newest) + 1));
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, fresh, { height: 120 });
      await jump(1_000);
    } finally {
      realClock();
    }
    expect(putIssueState.mock.calls).toEqual([[ISSUE.key, { last_read_seq: 7 }, keyedAttempt]]);
  } finally {
    reads.mockRestore();
    putIssueState.mockRestore();
    viewport.restore();
  }
});

test("a reader who leaves after a failed refresh and a loaded older page, and comes back, gets the first page read again, with no read mark before it answers and Retry if it fails", async () => {
  const viewport = installIntersectionObserver();
  let first = Promise.withResolvers<CommentThreadPage>();
  const reads = spyOn(api, "listCommentThreads").mockImplementation(async (_key, input) =>
    input?.before === undefined
      ? first.promise
      : { before: null, remaining: 0, threads: [commentThread("c-2", 2)] }
  );
  const firstReads = () => reads.mock.calls.filter(([, input]) => input?.before === undefined);
  try {
    const client = seededClient({
      comments: [commentThread("c-4", 4), commentThread("c-3", 3)],
      more: true,
    });
    readSeeds(client);
    const left = drawThreads(client);
    await rowDrawn("reply:c-4");
    const key = issueCommentThreadsQuery(ISSUE.key).queryKey;
    act(() => {
      void client.invalidateQueries({ queryKey: key });
    });
    await waitFor(() => expect(firstReads()).toHaveLength(1));
    act(() => screen.getByRole("button", { name: /^Show more/u }).click());
    await act(async () => first.reject(readOutage()));
    await rowDrawn("reply:c-2");
    await screen.findByRole("alert");
    left.unmount();
    const readBefore = firstReads().length;

    first = Promise.withResolvers<CommentThreadPage>();
    drawThreads(client);
    const newest = await rowDrawn("reply:c-4");
    const older = await rowDrawn("reply:c-3");
    await waitFor(() =>
      expect(firstReads(), "coming back reads the first page").toHaveLength(readBefore + 1)
    );
    expect(watchers(viewport, newest), "the stale newest row is watched for the read mark").toBe(
      watchers(viewport, older)
    );
    await act(async () => first.reject(readOutage()));
    const line = await screen.findByRole("alert");
    expect(line.textContent).toContain("Couldn't refresh this issue's threads.");

    first = Promise.withResolvers<CommentThreadPage>();
    first.resolve({
      before: CURSOR,
      remaining: 1,
      threads: [commentThread("c-5", 5), commentThread("c-4", 4), commentThread("c-3", 3)],
    });
    act(() => inside(line).getByRole("button", { name: "Retry" }).click());
    await rowDrawn("reply:c-5");
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  } finally {
    reads.mockRestore();
    viewport.restore();
  }
});

test("under Agents, a refresh of the handoffs that fails keeps every handoff row, says so with Retry, and Retry reads the handoffs again and clears the line", async () => {
  const handoffs = [
    handoff("handoff-5", "2026-11-26T12:05:00Z"),
    handoff("handoff-4", "2026-11-26T12:04:00Z"),
  ];
  const refresh = spyOn(api, "listHandoffs").mockRejectedValue(readOutage());
  try {
    const client = seededClient({ handoffs });
    readSeeds(client);
    drawThreads(client, "&section=agents");
    const newest = await rowDrawn("handoff:handoff-5");
    const older = await rowDrawn("handoff:handoff-4");
    expect(screen.queryByRole("alert")).toBeNull();
    const key = handoffsQuery(ISSUE.key).queryKey;
    await act(() => client.invalidateQueries({ queryKey: key }));
    await waitFor(() => expect(client.getQueryState(key)?.status).toBe("error"));
    const line = await screen.findByRole("alert");
    expect(line.textContent).toContain("Couldn't refresh this issue's threads.");
    expect(await rowDrawn("handoff:handoff-5")).toBe(newest);
    expect(await rowDrawn("handoff:handoff-4")).toBe(older);

    refresh.mockResolvedValue([handoff("handoff-6", "2026-11-26T12:06:00Z"), ...handoffs]);
    act(() => inside(line).getByRole("button", { name: "Retry" }).click());
    await rowDrawn("handoff:handoff-6");
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(await rowDrawn("handoff:handoff-5")).toBe(newest);
  } finally {
    refresh.mockRestore();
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
