import { afterEach, describe, expect, jest, spyOn } from "bun:test";
import type {
  Ask,
  AskRead,
  AskThreadRow,
  CommentRead,
  CommentThreadPage,
  DispatchEvent,
  Handoff,
  HandoffSummary,
  IssueAskThreadRow,
  IssueDetails,
  MessageThreadPage,
  MyReplyRow,
  MyReplyThreadRow,
  UserIssueState,
} from "@legion/contracts";
import { onlineManager, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  cleanup,
  within as inside,
  render,
  renderHook,
  screen,
  waitFor,
} from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { HttpResponse, http } from "msw";
import { type ReactNode, use, useRef } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
import { appQueryClient } from "../../__tests__/app-query-client";
=======
import { movedThreadPage } from "../../__tests__/comment-fixture";
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
import { jump, realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import {
  focusedName,
  heldNotDisabled,
  pressHeld,
  pressWithoutConnection,
} from "../../__tests__/held-press";
import {
  dwellOn,
  type IntersectionControl,
  installIntersectionObserver,
} from "../../__tests__/intersection-observer";
import { expectNothingActsAtOnce, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { answerAskAnswers, answerIssueStates } from "../../__tests__/send-answers";
import { test } from "../../__tests__/unmounting-test";
import { ApiError, api, errorWorthRetry, NetworkError } from "../../api/client";
import { eventRefreshTargets, lostConnectionReads } from "../../api/event-refresh";
import { keepItemRefusals } from "../../api/item-refusals";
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
import { DispatchQueryClient } from "../../api/query-client";
import { forgetUndrawnReads, refreshQueries, trackQueryFetches } from "../../api/query-refresh";
import { readContext } from "../../api/read-purpose";
import { pressOfSave, pressSaveStarts } from "../../components/focus-place";
import { PanelShown } from "../../components/KeptPanel";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useFocusAfterPress } from "../../components/press-focus";
import { useKeymap, useKeymapScope } from "../../hooks/keymap";
import { readOut } from "../../hooks/read-button";
import { landOnPageMain } from "../../lib/page-main";
import { dashboardRepliesQuery } from "../dashboard/unread-replies";
import { useAskThreadRead } from "../inbox/useAskThreadRead";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import askBody from "../issue-page/threads/fixtures/ask.json";
import asksBody from "../issue-page/threads/fixtures/asks-thread.json";
import commentBody from "../issue-page/threads/fixtures/comment-head.json";
import commentsBody from "../issue-page/threads/fixtures/comments-in.json";
import agentMessagesBody from "../issue-page/threads/fixtures/messages-none.json";
import { type IssueRoute, parseIssuePath } from "../refs/page-routes";
import { askQuery, commentQuery } from "../refs/reference-target";
import { issueThreadRow } from "./issue-thread-rows";
import ThreadsTab from "./ThreadsTab";
import { threadEventsQuery } from "./thread-events";
import {
  entryRecord,
  issueAskThreadsQuery,
  issueCommentThreadsQuery,
  useIssueThread,
  useIssueThreads,
} from "./useIssueThreads";

const ISSUE = {
  key: "CORE-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  title: "Threads of one issue",
};
const CURSOR = "2026-11-26T11:38:06.000000Z,00000000-0000-0000-0000-000000000001";
const COMMENTS = (commentsBody as unknown as CommentThreadPage).threads ?? [];
const AGENT_THREADS =
  movedThreadPage(agentMessagesBody as unknown as MessageThreadPage).threads ?? [];
const ASK_THREAD = firstAskThread();
const clients: QueryClient[] = [];
const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const client of clients) client.clear();
  clients.length = 0;
  onlineManager.setOnline(true);
  for (const stub of restores.splice(0)) stub.mockRestore();
});

function firstAskThread() {
  const first = (asksBody as unknown as { threads: (AskThreadRow & IssueAskThreadRow)[] })
    .threads[0];
  if (first === undefined) throw new Error("the recorded page holds no ask thread");
  return first;
}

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
  const client = new DispatchQueryClient({
    defaultOptions: {
      queries: {
        gcTime: Number.POSITIVE_INFINITY,
        retry: false,
        retryDelay: 0,
        staleTime: Number.POSITIVE_INFINITY,
      },
    },
  });
  keepItemRefusals(client);
  clients.push(client);
  const replies = [...(seed.replies ?? [])];
  client.setQueryData(
    issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
    page(seed.comments ?? [], seed.more ?? false)
  );
  client.setQueryData(
    issueCommentThreadsQuery(ISSUE.key, { person: "none" }).queryKey,
    page(AGENT_THREADS, false)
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
        <ThreadsTab
          issueKey={ISSUE.key}
          priorities={ISSUE}
          record={undefined}
          title={ISSUE.title}
        />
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

test.each([
  ["are all refused", { "detail-ask": 404, "other-ask": 403 }, 404],
  ["are refused and lost", { "detail-ask": 404, "other-ask": 503 }, 503],
] as const)(
  "where the records of threads %s, one that a second try can help names the failure",
  async (_what, answers: Readonly<Record<string, number>>, named) => {
    const asks = spyOn(api, "getAsk").mockImplementation(async (id) => {
      throw new ApiError(answers[id] ?? 500, { error: "no" });
    });
    try {
      const list = hookOf(
        "waiting",
        seededClient({ replies: [...UNREAD, unread("ask", "other-ask")] })
      );
      await waitFor(() => expect(asks).toHaveBeenCalledTimes(2));
      await waitFor(() =>
        expect(errorWorthRetry(list.current.retry.reads.map((read) => read.error))).toHaveProperty(
          "status",
          named
        )
      );
    } finally {
      asks.mockRestore();
    }
  }
);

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
          <ThreadsTab
            issueKey={ISSUE.key}
            priorities={ISSUE}
            record={undefined}
            title={ISSUE.title}
          />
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

function drawWaiting(client: QueryClient, search = "", section = "waiting"): void {
  render(
    <MemoryRouter
      initialEntries={[`/issues/${ISSUE.key}/threads?threads=1&section=${section}${search}`]}
    >
      <QueryClientProvider client={client}>
        <main>
          <ThreadsTab
            issueKey={ISSUE.key}
            priorities={ISSUE}
            record={undefined}
            title={ISSUE.title}
          />
        </main>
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

function focusedControl(): string | null | undefined {
  const focused = document.activeElement;
  if (focused === document.body) return "the page body";
  if (focused?.matches("main") === true) return "the page's main part";
  return focused?.getAttribute("aria-label") ?? focused?.textContent;
}

function aSaveLands(): void {
  const lands = pressSaveStarts(pressOfSave());
  act(() => lands(true));
}

test("Waiting on me that is refused after a save gives the focus of its row to the list's controls, and moves no focus with no save", async () => {
  const replies = spyOn(api, "listMyReplies").mockRejectedValue(refusal());
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    for (const saves of [false, true]) {
      const client = seededClient({ replies: UNREAD.slice(0, 1) });
      trackQueryFetches(client);
      drawWaiting(client);
      if (saves) aSaveLands();
      const title = focusedTitle("healthy-message");
      await act(() =>
        client.refetchQueries({ queryKey: dashboardRepliesQuery(ISSUE.key).queryKey })
      );
      await act(afterFrameAndTasks);
      expect(screen.getByText("Couldn't load this issue's threads.")).toBeVisible();
      expect(title.isConnected, "the row stayed").toBe(false);
      expect(screen.getByRole("button", { name: /^Waiting on me/u })).toHaveTextContent("1");
      expect(focusedControl()).toBe(saves ? "View" : "the page body");
      cleanup();
    }
  } finally {
    stopFocusFixup();
    replies.mockRestore();
  }
});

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

test("a focused Waiting row that its record takes out of State: Open stays in its place under the focus, and goes once the focus leaves it", async () => {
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
    const title = focusedTitle("late-comment");

    await act(async () => gate.resolve({ ...rootRead, comment: resolved }));
    await afterFrameAndTasks();

    expect(document.querySelector('[data-inbox-row="reply:late-comment"]')).not.toBeNull();
    expect(document.activeElement).toBe(title);

    const healthy = document.querySelector<HTMLElement>('[data-inbox-row="reply:healthy-message"]');
    act(() => healthy?.focus());
    await waitFor(() =>
      expect(document.querySelector('[data-inbox-row="reply:late-comment"]')).toBeNull()
    );
  } finally {
    held.mockRestore();
  }
});

test("a focused last Waiting row that its record takes out of State: Open stays in its place under the focus, and the list says it is empty once the focus leaves it", async () => {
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
    const title = focusedTitle("last-comment");

    await act(async () => gate.resolve({ ...rootRead, comment: resolved }));
    await afterFrameAndTasks();

    expect(document.querySelector('[data-inbox-row="reply:last-comment"]')).not.toBeNull();
    expect(document.querySelector("[data-issue-threads-empty]")).toBeNull();
    expect(document.activeElement).toBe(title);

    act(() => screen.getByRole("searchbox", { name: "Search threads" }).focus());
    await waitFor(() =>
      expect(document.querySelector("[data-issue-threads-empty]")).not.toBeNull()
    );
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

const timedOut = () => new ApiError(503, { code: "REFERENCES_TIMEOUT", error: "test timeout" });

function stubThreadsReads(failing: readonly ThreadsRead[], replies: readonly MyReplyRow[] = []) {
  const asked: Partial<Record<ThreadsRead, number>> = {};
  const second = Promise.withResolvers<void>();
  const third = new Map(failing.map((name) => [name, Promise.withResolvers<void>()] as const));
  async function read<T>(name: ThreadsRead, answer: T): Promise<T> {
    const attempt = (asked[name] ?? 0) + 1;
    asked[name] = attempt;
    const own = third.get(name);
    if (own === undefined) return answer;
    if (attempt === 1) throw timedOut();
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
    spyOn(api, "listCommentThreads").mockImplementation((_key, query) =>
      read(
        "comments",
        query?.person === "none"
          ? NO_THREADS
          : { ...NO_THREADS, threads: [commentThread("only-comment", 0)] }
      )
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
          <ThreadsTab
            issueKey={ISSUE.key}
            priorities={ISSUE}
            record={undefined}
            title={ISSUE.title}
          />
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
    message: "Couldn't load some of this issue's threads.",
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
    await reads.endSecond(timedOut());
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
  await reads.endSecond(timedOut());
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
  const inbox = spyOn(api, "getInbox").mockRejectedValue(timedOut());
  restores.push(inbox);
  const before = inbox.mock.calls.length;
  await act(async () => {
    await client.refetchQueries({ exact: true, queryKey: inboxQuery().queryKey });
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
    throw timedOut();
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
  await reads.endSecond(timedOut());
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

test("the Retry of the three failed Agents reads keeps the focus as the threads answer before the handoffs, and leaves it on View once the handoffs arrive", async () => {
  const user = userEvent.setup();
  const whole = "Couldn't load this issue's threads.";
  const part = "Couldn't load some of this issue's threads.";
  const reads = stubThreadsReads(["messages", "comments", "handoffs"]);
  const { control: retry } = await drawThreadsWith("Retry", "&section=agents");
  expect(screen.queryAllByText(whole)).toHaveLength(1);
  expect(threadRowIds()).toEqual([]);
  const asked = reads.asked();
  expect([asked.messages, asked.handoffs]).toEqual([1, 1]);

  act(() => retry.focus());
  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(reads.asked()).toEqual({ ...asked, comments: 2, handoffs: 2, messages: 2 })
  );
  await afterFrameAndTasks();
  expectHeld(retry, "Retry", "Retrying…");
  expect(screen.queryAllByText(whole)).toHaveLength(1);
  await reads.endSecond(timedOut());
  await waitFor(() => expect(retry.textContent).toBe("Retry"));
  await afterFrameAndTasks();

  await pressHeld(user, retry, {
    name: "Retry",
    sent: () => (reads.asked().handoffs ?? 0) - 2,
  });
  expect(reads.asked()).toEqual({ ...asked, comments: 3, handoffs: 3, messages: 3 });
  await reads.answerThird("messages");
  await reads.answerThird("comments");
  await waitFor(() => expect(threadRowIds()).toEqual([AGENT_ROW]));
  await afterFrameAndTasks();
  const row = agentRow();
  expect(screen.queryAllByText(whole)).toHaveLength(0);
  expect(screen.queryAllByText(part)).toHaveLength(1);
  expectHeld(retry, "Retry", "Retrying…");
  expectNothingActsAtOnce();
  await user.keyboard("{Enter}");
  expect(reads.asked()).toEqual({ ...asked, comments: 3, handoffs: 3, messages: 3 });

  await reads.answerThird("handoffs");
  await waitFor(() => expect(retry.isConnected).toBe(false));
  await afterFrameAndTasks();
  expect(screen.queryAllByText(part)).toHaveLength(0);
  expect(threadRowIds()).toEqual(["handoff:handoff-back", AGENT_ROW]);
  expect(agentRow() === row).toBe(true);
  expect(focusedName(screen.getByRole("button", { name: "View" }), "View")).toBe("View");
  expectNothingActsAtOnce();
  expect(reads.asked()).toEqual({ ...asked, comments: 3, handoffs: 3, messages: 3 });
});

test("Agents holds the issue's handoffs among its agent threads by the time each was written, and All holds none", () => {
  const thread = AGENT_THREADS[0];
  if (thread === undefined) throw new Error("the recorded page holds no agent thread");
  const handoffs = [
    handoff("handoff-before", "2026-11-26T11:00:00Z"),
    handoff("handoff-after", "2026-11-26T12:00:00Z"),
  ];

  const agents = readThreads("agents", { handoffs });
  const all = readThreads("all", { handoffs });

  expect(agents.pending).toBe(false);
  expect(agents.rows.map(entryRecord)).toEqual([
    "handoff-after",
    thread.comment.id,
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
      AGENT_THREADS.map((thread) => thread.comment.id)
    );

    render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1&section=agents`]}>
        <QueryClientProvider client={client}>
          <ThreadsTab
            issueKey={ISSUE.key}
            priorities={ISSUE}
            record={undefined}
            title={ISSUE.title}
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    expect(await screen.findByText("Couldn't load some of this issue's threads.")).toBeTruthy();
    expect(screen.queryByText("Couldn't load this issue's threads.")).toBeNull();
    const drawn = () =>
      [...document.querySelectorAll("[data-issue-threads-list] [data-inbox-row]")].map((row) =>
        row.getAttribute("data-inbox-row")
      );
    expect(drawn()).toHaveLength(AGENT_THREADS.length);

    lost.mockResolvedValue([handoff("handoff-back", "2026-11-26T12:00:00Z")]);
    act(() => screen.getByRole("button", { name: "Retry" }).click());
    await waitFor(() => expect(drawn()).toContain("handoff:handoff-back"));
    expect(
      document.querySelector(
        '[data-inbox-row="handoff:handoff-back"] [role="img"] svg[data-sign="handoff"]'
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
          <ThreadsTab
            issueKey={ISSUE.key}
            priorities={ISSUE}
            record={undefined}
            title={ISSUE.title}
          />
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
  answerRequests(http.get("/api/v1/asks/:id", absent), http.get("/api/v1/comments/:id", absent));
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
    act(() => viewportOf(window).setViewport({ width: 1_440 }));
    drawThreads(seededClient({ comments: [commentThread("c-5", 5)] }));
    const tab = document.querySelector<HTMLElement>("[data-issue-threads]");
    if (tab === null) throw new Error("the Threads tab is not drawn");
    expect(tab.dataset.issueThreads).toBe("columns");
    const first = screen.getByRole("button", { name: "New thread" });
    act(() => {
      first.focus();
      first.click();
    });
    const box = await screen.findByRole("textbox", { name: "Comment" });
    await waitFor(() => expect(document.activeElement).toBe(box));

    act(() => viewportOf(window).setViewport({ width: 700 }));
    expect(tab.dataset.issueThreads).toBe("single");
    await waitFor(() => expect(first.isConnected).toBe(false));
    act(() => viewportOf(window).setViewport({ width: 1_440 }));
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
    act(() => viewportOf(window).setViewport({ width: windowWidth }));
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

function unavailable(): ApiError {
  return new ApiError(503, { error: "unavailable" });
}

test("one failed read of the list keeps the rows the other reads returned and says so in one line", async () => {
  const failed = spyOn(api, "listCommentThreads").mockRejectedValue(absent());
  try {
    const client = seededClient({});
    client.removeQueries({
      queryKey: issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
    });
    client.setQueryData(issueAskThreadsQuery(ISSUE.key).queryKey, page([ASK_THREAD], false));
    const list = hookOf("all", client);
    await waitFor(() => expect(list.current.partFailed).toBe(true));
    expect([list.current.pending, list.current.error]).toEqual([false, false]);
    expect(list.current.rows.map(entryRecord)).toEqual([ASK_THREAD.id]);

    render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1`]}>
        <QueryClientProvider client={client}>
          <ThreadsTab
            issueKey={ISSUE.key}
            priorities={ISSUE}
            record={undefined}
            title={ISSUE.title}
          />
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
    spyOn(api, "listAskThreads").mockRejectedValue(absent()),
  ];
  try {
    const client = seededClient({});
    for (const query of [
      issueCommentThreadsQuery(ISSUE.key, { person: "in" }),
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

test("rows a refetch pushes past the loaded pages come back with the next page, with no press, read in the background", async () => {
  const purposes: string[] = [];
  const next = spyOn(api, "listCommentThreads").mockImplementation(async () => {
    purposes.push(readContext().purpose);
    return { before: null, remaining: 0, threads: [commentThread("c-3", 3)] };
  });
  try {
    const client = seededClient({
      comments: [commentThread("c-5", 5), commentThread("c-4", 4), commentThread("c-3", 3)],
      more: true,
    });
    client.setQueryData(
      issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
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
        issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
        page(
          [commentThread("c-6", 6), commentThread("c-5", 5), commentThread("c-4", 4)],
          true,
          positionOf("c-4", 4)
        )
      );
    });
    await waitFor(() => expect(next).toHaveBeenCalledTimes(1));
    expect(next.mock.calls[0]?.[1]).toMatchObject({ before: positionOf("c-4", 4) });
    expect(purposes).toEqual(["background"]);
    await waitFor(() =>
      expect(list.current.rows.map(entryRecord)).toEqual(["c-6", "c-5", "c-4", "c-3"])
    );
  } finally {
    next.mockRestore();
  }
});

<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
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
=======
test("Agents draws its handoffs when its thread read fails, and its threads when its handoff read fails", async () => {
  const lostThreads = spyOn(api, "listCommentThreads").mockRejectedValue(absent());
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  try {
    const client = seededClient({ handoffs: [handoff("handoff-kept", "2026-11-26T12:00:00Z")] });
    client.removeQueries({
      queryKey: issueCommentThreadsQuery(ISSUE.key, { person: "none" }).queryKey,
    });
    const list = hookOf("agents", client);
    await waitFor(() => expect(list.current.partFailed).toBe(true));
    expect([list.current.pending, list.current.error]).toEqual([false, false]);
    expect(list.current.rows.map(entryRecord)).toEqual(["handoff-kept"]);
  } finally {
    lostThreads.mockRestore();
  }

  const lostHandoffs = spyOn(api, "listHandoffs").mockRejectedValue(absent());
  try {
    const client = seededClient({});
    client.removeQueries({ queryKey: handoffsQuery(ISSUE.key).queryKey });
    const list = hookOf("agents", client);
    await waitFor(() => expect(list.current.partFailed).toBe(true));
    expect([list.current.pending, list.current.error]).toEqual([false, false]);
    expect(list.current.rows.map(entryRecord)).toEqual(
      AGENT_THREADS.map((thread) => thread.comment.id)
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
        issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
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
  const next = spyOn(api, "listCommentThreads").mockRejectedValue(absent());
  try {
    const client = seededClient({ comments: [commentThread("c-4", 4), commentThread("c-3", 3)] });
    readSeeds(client);
    drawThreads(client);
    const kept = await rowDrawn("reply:c-3");
    await act(async () => {
      client.setQueryData(
        issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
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
      void client.invalidateQueries({
        queryKey: issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
      });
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
  const more = spyOn(api, "listAskThreads").mockResolvedValue({
    before: null,
    remaining: 0,
    threads: [],
  });
  try {
    const client = seededClient({});
    client.removeQueries({
      queryKey: issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
    });
    client.setQueryData(issueAskThreadsQuery(ISSUE.key).queryKey, page([ASK_THREAD], true));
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
    client.setQueryData(issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey, {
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
  await act(async () => list.current.more?.());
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
        issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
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
    client.setQueryData(issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey, {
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
        <ThreadsTab
          issueKey={ISSUE.key}
          priorities={ISSUE}
          record={undefined}
          title={ISSUE.title}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  expect(screen.getByRole("button", { name: /^Show more/u }).textContent).toBe(
    "Show more (5 left)"
  );
});

test("Retry after one failed read keeps the rows the other reads returned and the failure line until the read answers", async () => {
  const answer = Promise.withResolvers<CommentThreadPage>();
  const failed = spyOn(api, "listCommentThreads").mockRejectedValue(unavailable());
  try {
    const client = seededClient({});
    client.removeQueries({
      queryKey: issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
    });
    client.setQueryData(issueAskThreadsQuery(ISSUE.key).queryKey, page([ASK_THREAD], false));
    render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1`]}>
        <QueryClientProvider client={client}>
          <ThreadsTab
            issueKey={ISSUE.key}
            priorities={ISSUE}
            record={undefined}
            title={ISSUE.title}
          />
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
    ).toEqual([ASK_THREAD.id]);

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
      AGENT_THREADS.map((thread) => thread.comment.id)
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
    client.removeQueries({
      queryKey: issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
    });
    client.setQueryData(issueAskThreadsQuery(ISSUE.key).queryKey, page([ASK_THREAD], false));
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
      issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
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
        issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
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
      issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
      page(
        [commentThread("c-5", 5), commentThread("c-4", 4), commentThread("c-3", 3)],
        true,
        positionOf("c-3", 3)
      )
    );
    client.setQueryData(
      issueAskThreadsQuery(ISSUE.key).queryKey,
      page([{ ...ASK_THREAD, last_activity_at: "2026-11-26T12:03:30.000Z" }], false)
    );
    const list = hookOf("all", client);
    const before = list.current.rows.map(entryRecord);
    expect(before).toContain(ASK_THREAD.id);
    expect(before).toContain("c-3");

    await act(async () => {
      client.setQueryData(
        issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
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
      issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
      page([commentThread("c-5", 5), commentThread("c-4", 4), resolved], true, positionOf("c-3", 3))
    );
    const list = hookOf("all", client);
    expect(list.current.closed.has("c-3")).toBe(true);

    await act(async () => {
      client.setQueryData(
        issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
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
  const key = issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey;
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

test("the open thread its read takes out of Waiting on me stays in the list without its Unread mark until the reader closes it", () => {
  const client = seededClient({ replies: [unread("message", "healthy-message")] });
  type Props = { readonly open: string | undefined };
  const { rerender, result: list } = renderHook(
    ({ open }: Props) => useIssueThreads(ISSUE, "waiting", "alice", open),
    { ...within(client), initialProps: { open: "healthy-message" } as Props }
  );
  const drawn = () =>
    list.current.rows.map((entry) => [
      entryRecord(entry),
      entry.row.kind === "thread" ? entry.row.thread.unread : undefined,
      entry.thread?.unread,
      entry.unread,
    ]);
  expect(drawn()).toEqual([["healthy-message", true, true, undefined]]);

  act(() =>
    client.setQueryData(dashboardRepliesQuery(ISSUE.key).queryKey, {
      as_of: "2026-11-26T12:01:00Z",
      limit: 50,
      offset: 0,
      rows: [],
      total: 0,
    })
  );
  expect(drawn(), "once its read takes it out").toEqual([
    ["healthy-message", false, false, undefined],
  ]);
  const kept = list.current.rows[0];
  rerender({ open: "healthy-message" });
  expect(list.current.rows[0], "the kept row on the next draw").toBe(kept);

  rerender({ open: undefined });
  expect(drawn(), "once the reader closes it").toEqual([]);
});

test("an open thread retains Unread when pagination displaces it without a read", async () => {
  const answer = Promise.withResolvers<CommentThreadPage>();
  const next = spyOn(api, "listCommentThreads").mockReturnValue(answer.promise);
  try {
    const older = othersThread("c-3", 3, []);
    const key = issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey;
    const client = seededClient({ events: [writtenBy(5, "c-3")] });
    client.setQueryData(userStateQuery().queryKey, { [ISSUE.key]: issueState(4) });
    client.setQueryData(
      key,
      page([commentThread("c-5", 5), commentThread("c-4", 4), older], true, positionOf("c-3", 3))
    );
    const { result: list } = renderHook(
      () => useIssueThreads(ISSUE, "all", "alice", "c-3"),
      within(client)
    );
    const mark = () => {
      const row = list.current.rows.find((entry) => entryRecord(entry) === "c-3")?.row;
      return row?.kind === "thread" ? [row.thread.unread, row.thread.unread_count] : undefined;
    };
    expect(mark(), "before the unrelated update").toEqual([true, 1]);

    await act(async () => {
      client.setQueryData(
        key,
        page(
          [commentThread("c-6", 6), commentThread("c-5", 5), commentThread("c-4", 4)],
          true,
          positionOf("c-4", 4)
        )
      );
    });
    await waitFor(() => expect(next).toHaveBeenCalledTimes(1));
    expect(list.current.loadingMore).toBe(true);
    expect(mark(), "while pagination refills and the read position is unchanged").toEqual([
      true,
      1,
    ]);

    await act(async () => answer.resolve({ before: null, remaining: 0, threads: [older] }));
    await waitFor(() => expect(list.current.loadingMore).toBe(false));
    expect(mark(), "once the older page has returned").toEqual([true, 1]);
  } finally {
    next.mockRestore();
  }
});

test("an open thread that newer unread ones push out of a full Waiting on me keeps its Unread mark", () => {
  const client = seededClient({ replies: [unread("message", "healthy-message")] });
  const { result: list } = renderHook(
    () => useIssueThreads(ISSUE, "waiting", "alice", "healthy-message"),
    within(client)
  );
  act(() =>
    client.setQueryData(dashboardRepliesQuery(ISSUE.key).queryKey, {
      as_of: "2026-11-26T12:01:00Z",
      limit: 50,
      offset: 0,
      rows: [],
      total: 51,
    })
  );
  const row = list.current.rows.find((entry) => entryRecord(entry) === "healthy-message")?.row;
  expect(row?.kind === "thread" ? row.thread.unread : undefined).toBe(true);
});

type OpenKind = "ask" | "comment";

const OPEN_AT = "2026-11-26T12:05:00.000Z";

function openThreadPages(kind: OpenKind, held: boolean) {
  const comments = held ? [commentThread("open", 5), commentThread("c-4", 4)] : [];
  const read = askBody as unknown as AskRead;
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
  };
}

function setOpenThreadPages(client: QueryClient, kind: OpenKind, held: boolean): void {
  const pages = openThreadPages(kind, held);
  client.setQueryData(
    issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
    page(pages.comments, false)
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
  const ask = askBody as unknown as AskRead;
  client.setQueryData(askThreadQuery("open").queryKey, {
    ...ask,
    ask: { ...ask.ask, id: "open", issue_key: ISSUE.key },
  });
  client.setQueryData(["subscribers", ISSUE.key], { rows: [] });
  return client;
}

// SLOW(>=2s): it draws the Inbox's pane of a comment and an ask thread.
test.each(["comment", "ask"] as const)(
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
      spyOn(api, "getHandoff").mockReturnValue(held.promise),
    ];
    try {
      const user = userEvent.setup();
      const client = openThreadClient(kind);
      render(
        <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads/open?threads=1`]}>
          <QueryClientProvider client={client}>
            <ThreadsTab issueKey={ISSUE.key} priorities={ISSUE} record="open" title={ISSUE.title} />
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
  let onScreen: string | undefined = "reply:far-21";
  Element.prototype.getBoundingClientRect = function (this: Element) {
    if (this.hasAttribute("data-issue-threads-scroller")) return new DOMRect(0, 0, 800, 600);
    const row = this.getAttribute("data-inbox-row");
    if (row === null) return measure.call(this);
    return new DOMRect(0, row === onScreen ? 100 : 1_000, 800, 73);
  };
  try {
    const threads = Array.from({ length: 30 }, (_, index) =>
      commentThread(`far-${index}`, 59 - index)
    );
    render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1`]}>
        <QueryClientProvider client={seededClient({ comments: threads })}>
          <ThreadsTab
            issueKey={ISSUE.key}
            priorities={ISSUE}
            record={undefined}
            title={ISSUE.title}
          />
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
    onScreen = undefined;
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
        <ThreadsTab
          issueKey={ISSUE.key}
          priorities={ISSUE}
          record={undefined}
          title={ISSUE.title}
        />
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

test("a row that is on the screen again before the list drew it as gone far stays drawn", async () => {
  const control = installIntersectionObserver();
  const measure = Element.prototype.getBoundingClientRect;
  let onScreen = "";
  Element.prototype.getBoundingClientRect = function (this: Element) {
    if (this.hasAttribute("data-issue-threads-scroller")) return new DOMRect(0, 0, 800, 600);
    const row = this.getAttribute("data-inbox-row");
    if (row === null) return measure.call(this);
    return new DOMRect(0, row === onScreen ? 100 : 1_000, 800, 73);
  };
  try {
    drawThreadsTab(30);
    await waitFor(() => expect(heldRows()).toHaveLength(10));
    const scroller = document.querySelector("[data-issue-threads-scroller]");
    if (scroller === null) throw new Error("the list has no scroller");
    act(() => {
      control.away(threadsRow("far-1"), 5, scroller);
      control.away(threadsRow("far-2"), 5, scroller);
      onScreen = "reply:far-1";
      scroller.dispatchEvent(new Event("scroll"));
    });
    expect(heldRows(), "the row that stayed far").toContain("reply:far-2");
    expect(heldRows(), "the row on the screen again").not.toContain("reply:far-1");
  } finally {
    Element.prototype.getBoundingClientRect = measure;
    control.restore();
  }
});

test("Home draws a row that was put away before the next frame, also when the observer reports the row near before the scroll event", async () => {
  const control = installIntersectionObserver();
  const measure = Element.prototype.getBoundingClientRect;
  let scrolled = 2_000;
  Element.prototype.getBoundingClientRect = function (this: Element) {
    if (this.hasAttribute("data-issue-threads-scroller")) return new DOMRect(0, 0, 800, 600);
    if (!this.hasAttribute("data-inbox-row")) return measure.call(this);
    const index = [...(this.parentElement?.children ?? [])].indexOf(this);
    return new DOMRect(0, index * 73 - scrolled, 800, 73);
  };
  try {
    drawThreadsTab(30);
    await waitFor(() => expect(heldRows()).toHaveLength(7));
    const scroller = document.querySelector("[data-issue-threads-scroller]");
    if (scroller === null) throw new Error("the list has no scroller");
    const second = threadsRow("far-1");
    act(() => control.away(second, 5, scroller));
    expect(heldRows(), "the row that was put away").toContain("reply:far-1");
    act(() => {
      scrolled = 0;
      control.show(second);
      scroller.dispatchEvent(new Event("scroll"));
      expect(heldRows(), "the row in the frame after the jump").not.toContain("reply:far-1");
    });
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

test("a scroll leaves no held row on the screen when the rows it draws are lower than the room they were given", async () => {
  const control = installIntersectionObserver();
  const measure = Element.prototype.getBoundingClientRect;
  const tall = (element: Element) => {
    if (element.hasAttribute("data-issue-threads-read")) return 0;
    return element.hasAttribute("data-inbox-row-held") ? 73 : 40;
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
    drawThreadsTab(30);
    await waitFor(() => expect(heldRows()).toHaveLength(10));
    const scroller = scrollerOf();
    if (scroller === null) throw new Error("the list has no scroller");
    const rows = () => Array.from(scroller.querySelectorAll('ul[aria-label="Threads"] > li'));
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 100 });
    Object.defineProperty(scroller, "scrollHeight", {
      configurable: true,
      get: () => rows().reduce((sum, row) => sum + tall(row), 0),
    });
    act(() => {
      scroller.scrollTop = 800;
      scroller.dispatchEvent(new Event("scroll"));
    });
    const heldInView = rows()
      .filter((row) => {
        const box = row.getBoundingClientRect();
        return row.hasAttribute("data-inbox-row-held") && box.bottom > 0 && box.top < 100;
      })
      .map((row) => row.getAttribute("data-inbox-row"));
    expect(heldInView).toEqual([]);
    expect(scroller.scrollTop, "the scroller stays where the reader put it").toBe(800);
  } finally {
    Element.prototype.getBoundingClientRect = measure;
    control.restore();
  }
});

test("a scroll over rows that stay held after they are drawn looks once more and ends", async () => {
  const control = installIntersectionObserver();
  const measure = Element.prototype.getBoundingClientRect;
  const hasAttribute = Element.prototype.hasAttribute;
  const inList = (element: Element) =>
    element.parentElement?.getAttribute("aria-label") === "Threads";
  const scrollerOf = () => document.querySelector<HTMLElement>("[data-issue-threads-scroller]");
  let looks = 0;
  try {
    drawThreadsTab(30);
    await waitFor(() => expect(heldRows()).toHaveLength(10));
    const scroller = scrollerOf();
    if (scroller === null) throw new Error("the list has no scroller");
    Element.prototype.hasAttribute = function (this: Element, name: string) {
      return (name === "data-inbox-row-held" && inList(this)) || hasAttribute.call(this, name);
    };
    Element.prototype.getBoundingClientRect = function (this: Element) {
      if (this === scroller) {
        looks += 1;
        if (looks > 50) throw new Error("the scroll looks at its rows without end");
        return new DOMRect(0, 0, 800, 100);
      }
      if (!inList(this)) return measure.call(this);
      const at = Array.from(this.parentElement?.children ?? []).indexOf(this);
      return new DOMRect(0, 40 * at - scroller.scrollTop, 800, 40);
    };
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 100 });
    Object.defineProperty(scroller, "scrollHeight", { configurable: true, value: 1_200 });
    act(() => {
      scroller.scrollTop = 800;
      scroller.dispatchEvent(new Event("scroll"));
    });
    expect(looks, "the scroll's two looks and the list's viewport anchor's one").toBe(3);
  } finally {
    Element.prototype.getBoundingClientRect = measure;
    Element.prototype.hasAttribute = hasAttribute;
    control.restore();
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
          <ThreadsTab
            issueKey={ISSUE.key}
            priorities={ISSUE}
            record={undefined}
            title={ISSUE.title}
          />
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

    act(() => {
      scroller.scrollTop = 0;
      scroller.dispatchEvent(new Event("scroll"));
      for (const id of ["far-28", "far-29"]) control.away(threadsRow(id), 5, scroller);
      scroller.scrollTop = scroller.scrollHeight - 100;
      scroller.dispatchEvent(new Event("scroll"));
    });
    const heldInView = rows().filter((row) => {
      const box = row.getBoundingClientRect();
      return row.hasAttribute("data-inbox-row-held") && box.bottom > 0 && box.top < 100;
    });
    expect(
      heldInView,
      "a row that went far on a jump to the top is drawn when the reader is back at the end before it is held"
    ).toEqual([]);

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
        <ThreadsTab
          issueKey={ISSUE.key}
          priorities={ISSUE}
          record={undefined}
          title={ISSUE.title}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function shownJump(): HTMLElement | null {
  const jump = document.querySelector<HTMLElement>('[data-testid="jump-to-latest"]');
  for (let at: HTMLElement | null = jump; at !== null; at = at.parentElement) {
    if (at.style.visibility === "hidden") return null;
  }
  return jump;
}

async function jumpDrawn(label: RegExp): Promise<HTMLElement> {
  return await waitFor(() => {
    const jump = shownJump();
    if (jump === null) throw new Error("the list shows no Jump to latest");
    expect(jump.textContent).toMatch(label);
    return jump;
  });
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

function askWithOptions(
  id: string,
  minute: number,
  labels: readonly string[] = ["Leave them out", "Keep them"]
) {
  const ask = othersAsk(id, minute);
  const options = labels.map((label) => ({ label }));
  return { ...ask, options, thread: { ...ask.thread, ask: { ...ask.thread.ask, options } } };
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
  const refresh = spyOn(api, "listCommentThreads").mockRejectedValue(unavailable());
  try {
    const client = seededClient({ comments });
    readSeeds(client);
    drawThreads(client);
    const newest = await rowDrawn("reply:c-5");
    const key = issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey;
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
  const refresh = spyOn(api, "listCommentThreads").mockRejectedValue(unavailable());
  try {
    const client = seededClient({ comments });
    readSeeds(client);
    drawThreads(client);
    const newest = await rowDrawn("reply:c-5");
    expect(screen.queryByRole("alert")).toBeNull();
    const key = issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey;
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
    const key = issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey;
    act(() => {
      void client.invalidateQueries({ queryKey: key });
    });
    await waitFor(() => expect(reads).toHaveBeenCalledTimes(1));
    act(() => screen.getByRole("button", { name: /^Show more/u }).click());
    await act(async () => refreshed.reject(unavailable()));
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

<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
test("after a refresh of the cached list that failed, an older page that is refused takes no row, and the line offers Retry", async () => {
  const reads = spyOn(api, "listCommentThreads").mockImplementation(async (_key, input) => {
    throw input?.before === undefined ? unavailable() : absent();
=======
for (const [refresh, older, retries] of [
  ["refused", "answered", 0],
  ["failed", "refused", 1],
  ["refused", "failed", 0],
] as const) {
  test(`after a refresh of the cached list that was ${refresh} and an older page that was ${older}, the line ${retries === 1 ? "offers" : "offers no"} Retry`, async () => {
    const answers = { failed: unavailable, refused: absent };
    const reads = spyOn(api, "listCommentThreads").mockImplementation(async (_key, input) => {
      if (input?.before === undefined) throw answers[refresh]();
      if (older !== "answered") throw answers[older]();
      return { before: null, remaining: 0, threads: [commentThread("c-2", 2)] };
    });
    try {
      const client = seededClient({
        comments: [commentThread("c-4", 4), commentThread("c-3", 3)],
        more: true,
      });
      readSeeds(client);
      drawThreads(client);
      await rowDrawn("reply:c-4");
      const key = issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey;
      await act(() => client.invalidateQueries({ queryKey: key }));
      const line = (await screen.findByText(/^Couldn't refresh this issue's threads\./u)).closest(
        "[role=alert]"
      ) as HTMLElement;
      act(() => screen.getByRole("button", { name: /^Show more/u }).click());
      await waitFor(() =>
        expect(reads.mock.calls.some(([, input]) => input?.before === CURSOR)).toBe(true)
      );
      await waitFor(() => expect(client.isFetching()).toBe(0));
      if (older === "answered") await rowDrawn("reply:c-2");
      await waitFor(() =>
        expect(inside(line).queryAllByRole("button", { name: "Retry" })).toHaveLength(retries)
      );
    } finally {
      reads.mockRestore();
    }
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  });
  try {
    const client = seededClient({
      comments: [commentThread("c-4", 4), commentThread("c-3", 3)],
      more: true,
    });
    readSeeds(client);
    drawThreads(client);
    await rowDrawn("reply:c-4");
    const key = issueCommentThreadsQuery(ISSUE.key).queryKey;
    await act(() => client.invalidateQueries({ queryKey: key }));
    const line = (await screen.findByText(/^Couldn't refresh this issue's threads\./u)).closest(
      "[role=alert]"
    ) as HTMLElement;
    act(() => screen.getByRole("button", { name: /^Show more/u }).click());
    await waitFor(() =>
      expect(reads.mock.calls.some(([, input]) => input?.before === CURSOR)).toBe(true)
    );
    await waitFor(() => expect(client.isFetching()).toBe(0));
    await rowDrawn("reply:c-4");
    await rowDrawn("reply:c-3");
    expect(inside(line).getAllByRole("button", { name: "Retry" })).toHaveLength(1);
  } finally {
    reads.mockRestore();
  }
});

const POST_LISTS = {
  comments: {
    method: "listCommentThreads",
    queryKey: issueCommentThreadsQuery(ISSUE.key).queryKey,
  },
  messages: {
    method: "listMessageThreads",
    queryKey: issueMessageThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
  },
  questions: { method: "listAskThreads", queryKey: issueAskThreadsQuery(ISSUE.key).queryKey },
} as const;

function clientOfEveryList(): QueryClient {
  const client = seededClient({ comments: [commentThread("comments", 4)] });
  const [first] = MESSAGES_IN;
  if (first === undefined) throw new Error("the recorded page holds no message thread");
  client.setQueryData(
    POST_LISTS.messages.queryKey,
    page([{ ...first, message: { ...first.message, id: "messages" } }], false)
  );
  client.setQueryData(POST_LISTS.questions.queryKey, page([othersAsk("questions", 3)], false));
  return client;
}

test.each(Object.keys(POST_LISTS) as (keyof typeof POST_LISTS)[])(
  "the %s of All go once Dispatch refuses their list, the open one too, and come back with an answer, and every other row stays",
  async (refused) => {
    const { method, queryKey } = POST_LISTS[refused];
    const client = clientOfEveryList();
    const answer = client.getQueryData(queryKey)?.pages[0];
    const read = spyOn(api, method as "listCommentThreads");
    try {
      const list = renderHook(
        () => useIssueThreads(ISSUE, "all", "alice", refused),
        within(client)
      ).result;
      const records = () => list.current.rows.map(entryRecord).sort();
      const everyRow = Object.keys(POST_LISTS).sort();
      expect(records()).toEqual(everyRow);

      for (const error of [absent(), unavailable()]) {
        read.mockRejectedValue(error);
        await act(() => client.invalidateQueries({ queryKey }));
        await waitFor(() => expect(list.current.partFailed).toBe(true));
        expect(records()).toEqual(everyRow.filter((record) => record !== refused));
      }

      read.mockResolvedValue(answer as CommentThreadPage);
      await act(() => client.invalidateQueries({ queryKey }));
      await waitFor(() => expect(list.current.partFailed).toBe(false));
      expect(records()).toEqual(everyRow);
    } finally {
      read.mockRestore();
    }
  }
);

test("a row of All that goes once Dispatch refuses its list after a save gives its focus to the list's controls, and moves no focus with no save", async () => {
  const read = spyOn(api, "listCommentThreads").mockRejectedValue(absent());
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    for (const saves of [false, true]) {
      const client = clientOfEveryList();
      readSeeds(client);
      trackQueryFetches(client);
      drawWaiting(client, "", "all");
      if (saves) aSaveLands();
      const title = focusedTitle("comments");
      await act(() => client.refetchQueries({ queryKey: POST_LISTS.comments.queryKey }));
      await act(afterFrameAndTasks);
      expect(screen.getByText("Couldn't load some of this issue's threads.")).toBeVisible();
      expect(title).not.toBeInTheDocument();
      expect(focusedControl()).toBe(saves ? "View" : "the page body");
      cleanup();
    }
  } finally {
    stopFocusFixup();
    read.mockRestore();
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
    const key = issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey;
    act(() => {
      void client.invalidateQueries({ queryKey: key });
    });
    await waitFor(() => expect(firstReads()).toHaveLength(1));
    act(() => screen.getByRole("button", { name: /^Show more/u }).click());
    await act(async () => first.reject(unavailable()));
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
    await act(async () => first.reject(unavailable()));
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
  const refresh = spyOn(api, "listHandoffs").mockRejectedValue(unavailable());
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

<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
test("under Agents, the handoffs stay in the list while they are read again, an answer takes out the one it lacks, and the row in focus keeps its place", async () => {
  const message = AGENT_MESSAGES[0];
  if (message === undefined) throw new Error("the recorded page holds no agent thread");
=======
test("under Agents, a lost connection takes only the handoffs out of the list until they are read again, and the row in focus keeps its place", async () => {
  const thread = AGENT_THREADS[0];
  if (thread === undefined) throw new Error("the recorded page holds no agent thread");
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  const again = Promise.withResolvers<HandoffSummary[]>();
  const reads = spyOn(api, "listHandoffs").mockImplementation(() => again.promise);
  try {
    const handoffs = [handoff("handoff-5", "2026-11-26T12:05:00Z")];
    const client = seededClient({ handoffs });
    readSeeds(client);
    drawThreads(client, "&section=agents");
    await rowDrawn("handoff:handoff-5");
    const row = await rowDrawn(`reply:${thread.comment.id}`);
    act(() => row.focus());

    act(() => refreshQueries(client, lostConnectionReads));
    await waitFor(() => expect(reads).toHaveBeenCalled(), { timeout: 3_000 });
    await rowDrawn("handoff:handoff-5");
    expect(screen.queryByText("Loading threads…")).toBeNull();
    expect(row).toHaveFocus();

    await act(async () => again.resolve([]));
    await waitFor(() =>
      expect(document.querySelector('[data-inbox-row="handoff:handoff-5"]')).toBeNull()
    );
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
    expect(await rowDrawn(`reply:${message.message.id}`)).toBe(row);
=======
    expect(screen.queryByText("Loading threads…")).toBeNull();
    expect(await rowDrawn(`reply:${thread.comment.id}`)).toBe(row);
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
    expect(row).toHaveFocus();
  } finally {
    reads.mockRestore();
  }
});

test("under Agents, an open handoff stays while the handoffs are read again and leaves the list with the others when that read is refused", async () => {
  const again = Promise.withResolvers<HandoffSummary[]>();
  const reads = spyOn(api, "listHandoffs").mockImplementation(() => again.promise);
  try {
    const client = seededClient({ handoffs: [handoff("handoff-5", "2026-11-26T12:05:00Z")] });
    const list = renderHook(
      () => useIssueThreads(ISSUE, "agents", "alice", "handoff-5"),
      within(client)
    ).result;
    const records = () => list.current.rows.map(entryRecord);
    expect(records()).toContain("handoff-5");

    act(() => refreshQueries(client, lostConnectionReads));
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
    await waitFor(() => expect(reads).toHaveBeenCalled(), { timeout: 3_000 });
    expect(records()).toContain("handoff-5");
=======
    expect(records()).toEqual(AGENT_THREADS.map((thread) => thread.comment.id));
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
    expect(list.current.pending).toBe(false);

    await act(async () => again.reject(absent()));
    await waitFor(() => expect(list.current.partFailed).toBe(true));
    expect(records()).toEqual(AGENT_THREADS.map((thread) => thread.comment.id));
  } finally {
    reads.mockRestore();
  }
});

const NEWEST_HANDOFFS = Array.from({ length: 20 }, (_, index) =>
  handoff(`handoff-${index + 5}`, `2026-11-26T12:${String(59 - index).padStart(2, "0")}:00Z`)
);

<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
for (const [name, { empty, messages = true, search = "" }] of Object.entries<{
  readonly empty: string;
  readonly messages?: boolean;
=======
for (const [name, { empty, handoffs, search = "", threads = true }] of Object.entries<{
  readonly empty: string;
  readonly handoffs: readonly HandoffSummary[];
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  readonly search?: string;
  readonly threads?: boolean;
}>({
  "a list of nothing but handoffs": {
    empty: "No thread between agents on this issue.",
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
    messages: false,
=======
    handoffs: NEWEST_HANDOFFS.slice(0, 1),
    threads: false,
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  },
  "a search that only a handoff matches": {
    empty: "Nothing matches this text",
    search: "&q=implementer",
  },
})) {
  test(`under Agents, ${name}, forgotten while nothing drew it, shows on reopening that it loads, not that it is empty`, async () => {
    const handoffs = NEWEST_HANDOFFS.slice(0, 1);
    const again = Promise.withResolvers<HandoffSummary[]>();
    const reads = spyOn(api, "listHandoffs").mockImplementation(() => again.promise);
    try {
      const client = seededClient({ handoffs });
      if (!threads) {
        client.setQueryData(
          issueCommentThreadsQuery(ISSUE.key, { person: "none" }).queryKey,
          page([], false)
        );
      }
      readSeeds(client);
      drawThreads(client, `&section=agents${search}`);
      await rowDrawn("handoff:handoff-5");

      cleanup();
      act(() => forgetUndrawnReads(client, lostConnectionReads));
      drawThreads(client, `&section=agents${search}`);
      await waitFor(() => expect(screen.queryByText("Loading threads…")).toBeVisible());
      expect(document.querySelectorAll("[data-inbox-row]")).toHaveLength(0);
      expect(screen.queryByText(empty)).toBeNull();

      await waitFor(() => expect(reads).toHaveBeenCalled(), { timeout: 3_000 });
      await act(async () => again.resolve([...handoffs]));
      await rowDrawn("handoff:handoff-5");
      expect(screen.queryByText("Loading threads…")).toBeNull();
    } finally {
      reads.mockRestore();
    }
  });
}

test("under Agents, a list whose newest rows are all handoffs keeps them while they are read again", () => {
  const client = seededClient({ handoffs: NEWEST_HANDOFFS });
  const list = renderHook(() => useIssueThreads(ISSUE, "agents", "alice"), within(client)).result;
  expect(list.current.rows.map(entryRecord)).toEqual(NEWEST_HANDOFFS.map((row) => row.id));

  const reads = spyOn(api, "listHandoffs").mockReturnValue(new Promise(() => {}));
  try {
    act(() => refreshQueries(client, lostConnectionReads));
    expect(list.current.rows.map(entryRecord)).toEqual(NEWEST_HANDOFFS.map((row) => row.id));
    expect(list.current.pending).toBe(false);
  } finally {
    reads.mockRestore();
  }
});

test("under Agents, an open handoff whose list is lost at once leaves the list too", () => {
  const client = seededClient({ handoffs: [handoff("handoff-5", "2026-11-26T12:05:00Z")] });
  const list = renderHook(
    () => useIssueThreads(ISSUE, "agents", "alice", "handoff-5"),
    within(client)
  ).result;
  expect(list.current.rows.map(entryRecord)).toContain("handoff-5");

  const read = client.getQueryCache().find({ queryKey: handoffsQuery(ISSUE.key).queryKey });
  act(() =>
    read?.setState({
      data: undefined,
      error: absent(),
      errorUpdateCount: 1,
      fetchStatus: "idle",
      status: "error",
    })
  );
  expect(list.current.partFailed).toBe(true);
  expect(list.current.rows.map(entryRecord)).toEqual(
    AGENT_THREADS.map((thread) => thread.comment.id)
  );
});

const OPEN_HANDOFF = handoff("handoff-5", "2026-11-26T12:05:00Z");

const ACCESS_GROUP_CHANGED = {
  actor: { id: "alice", kind: "user" },
  created_at: "2026-11-26T12:10:00Z",
  id: 40,
  issue_key: null,
  notify: false,
  payload: { change: "updated", name: "crew" },
  project: "",
  seq: 0,
  type: "access_group.changed",
} as DispatchEvent;

const ACCESS_CHANGES = {
  "the connection is lost": lostConnectionReads,
  "an access group changes": eventRefreshTargets(ACCESS_GROUP_CHANGED, "alice"),
};

function handoffRead(words: string): Handoff {
  return { ...OPEN_HANDOFF, body: JSON.stringify({ summary: words }), field_trees: {} };
}

function drawOpenHandoff(client: QueryClient, width: number): () => void {
  const real = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return this.hasAttribute("data-issue-threads") ? width : (real?.get?.call(this) ?? 0);
    },
  });
  const absent = () => HttpResponse.json({ error: "not found" }, { status: 404 });
  answerRequests(http.get("/api/v1/asks/:id", absent), http.get("/api/v1/comments/:id", absent));
  readSeeds(client);
  client.setQueryData(handoffQuery(OPEN_HANDOFF.id).queryKey, handoffRead("Written before"));
  render(
    <MemoryRouter
      initialEntries={[`/issues/${ISSUE.key}/threads/${OPEN_HANDOFF.id}?threads=1&section=agents`]}
    >
      <QueryClientProvider client={client}>
        <main>
          <ThreadsTab
            issueKey={ISSUE.key}
            priorities={ISSUE}
            record={OPEN_HANDOFF.id}
            title={ISSUE.title}
          />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return () => {
    if (real !== undefined) Object.defineProperty(HTMLElement.prototype, "clientWidth", real);
  };
}

function paneHead(): HTMLElement | null {
  return document.querySelector<HTMLElement>(
    `[data-issue-threads-handoff="${OPEN_HANDOFF.id}"] [data-inbox-thread-subject]`
  );
}

function paneNamesAuthor(): boolean {
  const pane = document.querySelector<HTMLElement>(
    `[data-issue-threads-handoff="${OPEN_HANDOFF.id}"]`
  );
  if (pane === null) throw new Error("no open handoff is drawn");
  return pane.textContent?.includes("Implementer") === true;
}

async function handoffSays(words: string): Promise<void> {
  await waitFor(() => {
    const field = document.querySelector<HTMLElement>(
      `[data-issue-threads-handoff="${OPEN_HANDOFF.id}"] [data-handoff-field="summary"]`
    );
    expect(field).toHaveTextContent(words);
  });
}

test.each([1_440, 390])(
  "under Agents, an open handoff that is refused after a save gives its focus to the pane that says so at %i px, and moves no focus with no save",
  async (width) => {
    const listReads = spyOn(api, "listHandoffs").mockRejectedValue(refusal());
    const detailReads = spyOn(api, "getHandoff").mockRejectedValue(refusal());
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      for (const saves of [false, true]) {
        const client = seededClient({ handoffs: [OPEN_HANDOFF] });
        const restore = drawOpenHandoff(client, width);
        try {
          await handoffSays("Written before");
          if (saves) aSaveLands();
          const control = document.querySelector<HTMLElement>(
            `[data-issue-threads-handoff="${OPEN_HANDOFF.id}"] button`
          );
          act(() => control?.focus());
          expect(document.activeElement).toBe(control);

          act(() => refreshQueries(client, lostConnectionReads));
          expect(await screen.findByText("You can no longer see this item.")).toBeVisible();
          await act(afterFrameAndTasks);
          expect(control?.isConnected, "the handoff stayed").toBe(false);
          expect(focusedControl()).toBe(
            saves ? "You can no longer see this item." : "the page body"
          );
        } finally {
          cleanup();
          restore();
        }
      }
    } finally {
      stopFocusFixup();
      detailReads.mockRestore();
      listReads.mockRestore();
    }
  }
);

for (const [change, targets] of Object.entries(ACCESS_CHANGES)) {
  for (const [layout, width] of Object.entries({ "beside the list": 1_440, alone: 0 })) {
    test(`under Agents, when ${change}, an open handoff ${layout} keeps its head, its author and its text while they are read again, and then shows the text read again`, async () => {
      const list = Promise.withResolvers<HandoffSummary[]>();
      const detail = Promise.withResolvers<Handoff>();
      const listReads = spyOn(api, "listHandoffs").mockImplementation(() => list.promise);
      const detailReads = spyOn(api, "getHandoff").mockImplementation(() => detail.promise);
      const client = seededClient({ handoffs: [OPEN_HANDOFF] });
      const restore = drawOpenHandoff(client, width);
      try {
        await handoffSays("Written before");
        const head = paneHead();
        const back = screen.queryByRole("button", { name: "Back to the issue's threads" });
        expect(head).not.toBeNull();
        expect(paneNamesAuthor()).toBe(true);

        act(() => refreshQueries(client, targets));
        await waitFor(() => expect(detailReads).toHaveBeenCalled(), { timeout: 3_000 });
        await handoffSays("Written before");
        expect(paneNamesAuthor()).toBe(true);
        expect(screen.queryByText("Loading handoff…")).toBeNull();
        expect(paneHead()).toBe(head);
        expect(screen.queryByRole("button", { name: "Back to the issue's threads" })).toBe(back);

        await act(async () => detail.resolve(handoffRead("Read again")));
        await handoffSays("Read again");
        expect(paneNamesAuthor()).toBe(true);
        expect(paneHead()).toBe(head);
        await act(async () => list.resolve([OPEN_HANDOFF]));
        expect(paneHead()).toBe(head);
        await handoffSays("Read again");
      } finally {
        restore();
        detailReads.mockRestore();
        listReads.mockRestore();
      }
    });
  }

  test(`under Agents, when ${change}, an open handoff that the reader may no longer read says that they can no longer see it, and its text does not come back`, async () => {
    const listReads = spyOn(api, "listHandoffs").mockResolvedValue([]);
    const detailReads = spyOn(api, "getHandoff").mockRejectedValue(
      new ApiError(403, { code: "FORBIDDEN", error: "forbidden" })
    );
    const client = seededClient({ handoffs: [OPEN_HANDOFF] });
    const restore = drawOpenHandoff(client, 1_440);
    try {
      await handoffSays("Written before");

      act(() => refreshQueries(client, targets));
      expect(await screen.findByText("You can no longer see this item.")).toBeVisible();
      expect(screen.queryByText("Written before")).toBeNull();
      expect(detailReads).toHaveBeenCalled();
      expect(client.getQueryData(handoffQuery(OPEN_HANDOFF.id).queryKey)).toBeUndefined();
    } finally {
      restore();
      detailReads.mockRestore();
      listReads.mockRestore();
    }
  });

  test(`under Agents, when ${change}, a refusal of the open handoff's own read takes its text and its author out before the list is answered`, async () => {
    const list = Promise.withResolvers<HandoffSummary[]>();
    const listReads = spyOn(api, "listHandoffs").mockImplementation(() => list.promise);
    const detailReads = spyOn(api, "getHandoff").mockRejectedValue(
      new ApiError(403, { code: "FORBIDDEN", error: "forbidden" })
    );
    const client = seededClient({ handoffs: [OPEN_HANDOFF] });
    const restore = drawOpenHandoff(client, 1_440);
    try {
      await handoffSays("Written before");
      expect(paneNamesAuthor()).toBe(true);

      act(() => refreshQueries(client, targets));
      expect(await screen.findByText("Could not load the handoff.")).toBeVisible();
      expect(screen.queryByText("Written before")).toBeNull();
      expect(paneNamesAuthor()).toBe(false);
      expect(client.getQueryData(handoffQuery(OPEN_HANDOFF.id).queryKey)).toBeUndefined();

      const again = Promise.withResolvers<Handoff>();
      detailReads.mockImplementation(() => again.promise);
      act(() => refreshQueries(client, targets));
      expect(await screen.findByText("Loading handoff…")).toBeVisible();
      expect(paneNamesAuthor(), "the author came back while the next read was out").toBe(false);
      await act(async () =>
        again.reject(new ApiError(500, { code: "INTERNAL", error: "internal" }))
      );
      detailReads.mockRejectedValue(new ApiError(500, { code: "INTERNAL", error: "internal" }));
      expect(
        await screen.findByText("Could not load the handoff.", {}, { timeout: 5_000 })
      ).toBeVisible();
      expect(paneNamesAuthor(), "the author came back with a read that got no answer").toBe(false);

      detailReads.mockRejectedValue(new ApiError(403, { code: "FORBIDDEN", error: "forbidden" }));
      await act(async () => list.resolve([]));
      expect(await screen.findByText("You can no longer see this item.")).toBeVisible();
    } finally {
      restore();
      detailReads.mockRestore();
      listReads.mockRestore();
    }
  });
}

test.each([401, 403, 404])(
  "under Agents, a list of handoffs refused with %i takes the open handoff's text and author out until a read of the handoff succeeds",
  async (status) => {
    const own = Promise.withResolvers<Handoff>();
    const listReads = spyOn(api, "listHandoffs").mockRejectedValue(
      new ApiError(status, { code: "REFUSED", error: "refused" })
    );
    const detailReads = spyOn(api, "getHandoff").mockImplementation(() => own.promise);
    const client = seededClient({ handoffs: [OPEN_HANDOFF] });
    const restore = drawOpenHandoff(client, 1_440);
    const drawn = () => document.querySelector("[data-issue-threads]")?.textContent ?? "";
    try {
      await handoffSays("Written before");

      act(() => refreshQueries(client, lostConnectionReads));
      await waitFor(() => expect(drawn()).not.toContain("Written before"));
      expect(drawn(), "the author stayed while the handoff's own read was out").not.toContain(
        "Implementer"
      );

      detailReads.mockRejectedValue(new ApiError(500, { code: "INTERNAL", error: "internal" }));
      await act(async () => own.reject(new ApiError(500, { code: "INTERNAL", error: "internal" })));
      const { queryKey } = handoffQuery(OPEN_HANDOFF.id);
      await waitFor(() => expect(client.getQueryState(queryKey)?.status).toBe("error"), {
        timeout: 5_000,
      });
      expect(drawn()).not.toContain("Written before");
      expect(drawn(), "the author came back with a read that got no answer").not.toContain(
        "Implementer"
      );

      detailReads.mockResolvedValue(handoffRead("Written after"));
      act(() => refreshQueries(client, [{ queryKey }]));
      await waitFor(() => expect(drawn()).toContain("Written after"), { timeout: 5_000 });
      expect(paneNamesAuthor()).toBe(true);
    } finally {
      restore();
      detailReads.mockRestore();
      listReads.mockRestore();
    }
  }
);

test("under Agents, a first read of the open handoff refused with 401 takes its author out, and a later read with no answer does not bring it back", async () => {
  const listReads = spyOn(api, "listHandoffs").mockResolvedValue([OPEN_HANDOFF]);
  const detailReads = spyOn(api, "getHandoff").mockRejectedValue(
    new ApiError(401, { code: "UNAUTHORIZED", error: "unauthorized" })
  );
  const client = seededClient({ handoffs: [OPEN_HANDOFF] });
  const restore = drawOpenHandoff(client, 1_440);
  const { queryKey } = handoffQuery(OPEN_HANDOFF.id);
  try {
    await handoffSays("Written before");

    act(() => refreshQueries(client, [{ queryKey }]));
    expect(await screen.findByText("Could not load the handoff.")).toBeVisible();
    expect(paneNamesAuthor()).toBe(false);

    const failures = client.getQueryState(queryKey)?.errorUpdateCount ?? 0;
    detailReads.mockRejectedValue(new ApiError(500, { code: "INTERNAL", error: "internal" }));
    act(() => refreshQueries(client, [{ queryKey }]));
    await waitFor(
      () => expect(client.getQueryState(queryKey)?.errorUpdateCount).toBeGreaterThan(failures),
      { timeout: 5_000 }
    );
    expect(screen.queryByText("Written before")).toBeNull();
    expect(paneNamesAuthor()).toBe(false);
  } finally {
    restore();
    detailReads.mockRestore();
    listReads.mockRestore();
  }
});

test("under Agents, when the connection is lost and the open handoff's text cannot be read again for another reason, the pane keeps its head, its author and its text", async () => {
  const listReads = spyOn(api, "listHandoffs").mockResolvedValue([OPEN_HANDOFF]);
  const detailReads = spyOn(api, "getHandoff").mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "internal" })
  );
  const client = seededClient({ handoffs: [OPEN_HANDOFF] });
  const restore = drawOpenHandoff(client, 1_440);
  try {
    await handoffSays("Written before");
    const head = paneHead();

    act(() => refreshQueries(client, lostConnectionReads));
    const { queryKey } = handoffQuery(OPEN_HANDOFF.id);
    await waitFor(() => expect(client.getQueryState(queryKey)?.status).toBe("error"), {
      timeout: 5_000,
    });
    await handoffSays("Written before");
    expect(paneNamesAuthor()).toBe(true);
    expect(paneHead()).toBe(head);
  } finally {
    restore();
    detailReads.mockRestore();
    listReads.mockRestore();
  }
});

test("under Agents, when the connection is lost and neither the handoffs nor the open handoff's text can be read again, the pane keeps them under the line of the list", async () => {
  const listReads = spyOn(api, "listHandoffs").mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "internal" })
  );
  const detailReads = spyOn(api, "getHandoff").mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "internal" })
  );
  const client = seededClient({ handoffs: [OPEN_HANDOFF] });
  const restore = drawOpenHandoff(client, 1_440);
  try {
    await handoffSays("Written before");

    act(() => refreshQueries(client, lostConnectionReads));
    const line = await screen.findByText("Couldn't refresh this issue's threads.");
    expect(line).toBeVisible();
    await handoffSays("Written before");
    expect(paneNamesAuthor()).toBe(true);
    expect(screen.queryByText("Could not load this thread.")).toBeNull();
  } finally {
    restore();
    detailReads.mockRestore();
    listReads.mockRestore();
  }
});

test("under Agents, while the page has no connection after a gap, the open handoff keeps its head, its author and its text, and reads them when the connection is back", async () => {
  const listReads = spyOn(api, "listHandoffs").mockResolvedValue([OPEN_HANDOFF]);
  const detailReads = spyOn(api, "getHandoff").mockResolvedValue(handoffRead("Read again"));
  const client = seededClient({ handoffs: [OPEN_HANDOFF] });
  const restore = drawOpenHandoff(client, 1_440);
  try {
    await handoffSays("Written before");
    const head = paneHead();

    act(() => onlineManager.setOnline(false));
    act(() => refreshQueries(client, lostConnectionReads));
    await afterFrameAndTasks();
    await handoffSays("Written before");
    expect(screen.queryByText("Loading handoff…")).toBeNull();
    expect(paneNamesAuthor()).toBe(true);
    expect(paneHead()).toBe(head);
    expect(detailReads).not.toHaveBeenCalled();

    act(() => onlineManager.setOnline(true));
    await handoffSays("Read again");
    expect(paneNamesAuthor()).toBe(true);
    expect(paneHead()).toBe(head);
  } finally {
    act(() => onlineManager.setOnline(true));
    restore();
    detailReads.mockRestore();
    listReads.mockRestore();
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
  expect(shownJump()).toBeNull();

  Object.defineProperty(scroller, "scrollTop", { configurable: true, value: 600 });
  act(() => {
    scroller.dispatchEvent(new Event("scroll"));
  });
  const jumpTo = await jumpDrawn(/^Jump to latest · 2 new$/u);
  act(() => jumpTo.click());

  expect(scrolledTo).toEqual([{ top: 0 }]);
  expect(document.activeElement).toBe(document.querySelector('[data-inbox-row="reply:c-5"]'));
  Object.defineProperty(scroller, "scrollTop", { configurable: true, value: 0 });
  act(() => {
    scroller.dispatchEvent(new Event("scroll"));
  });
  await waitFor(() => expect(shownJump()).toBeNull());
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
  const missing = spyOn(api, "listCommentThreads").mockRejectedValue(timedOut());
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState(input.last_read_seq ?? 0)
  );
  try {
    const client = seededClient({});
    client.removeQueries({
      queryKey: issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
    });
    client.setQueryData(issueAskThreadsQuery(ISSUE.key).queryKey, page([ASK_THREAD], false));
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
  const jumpTo = await jumpDrawn(/^Jump to latest/u);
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
  const jumpTo = await jumpDrawn(/^Jump to latest/u);
  act(() => jumpTo.click());
  expect(document.activeElement).toBe(await rowDrawn("reply:shown-newest"));
});

for (const press of [
  "with a connection",
  "without a connection",
  "twice without a connection, after a page that failed,",
]) {
  test(`Show more pressed ${press} gives the focus to the first new row once the last page is in`, async () => {
    const failed = press.includes("failed");
    const lastPage = { before: null, remaining: 0, threads: [commentThread("c-3", 3)] };
    const next = spyOn(api, "listCommentThreads");
    if (failed) next.mockRejectedValue(absent());
    else next.mockResolvedValue(lastPage);
    const client = seededClient({
      comments: [commentThread("c-5", 5), commentThread("c-4", 4)],
      more: true,
    });
    try {
      render(
        <main>
          <MemoryRouter initialEntries={["/issues/CORE-1/threads?threads=1"]}>
            <QueryClientProvider client={client}>
              <ThreadsTab
                priorities={ISSUE}
                issueKey={ISSUE.key}
                record={undefined}
                title={ISSUE.title}
              />
            </QueryClientProvider>
          </MemoryRouter>
        </main>
      );
      const user = userEvent.setup();
      const more = await screen.findByRole("button", { name: "Show more" });
      if (failed) {
        await user.click(more);
        await screen.findByText("Could not load more threads.");
        next.mockReset().mockResolvedValue(lastPage);
      }
      if (press === "with a connection") {
        act(() => more.focus());
        await user.keyboard("{Enter}");
      } else {
        await pressWithoutConnection(user, more, "Show more", failed ? 2 : 1);
      }
      await waitFor(() => expect(more).not.toBeInTheDocument());
      expect(next).toHaveBeenCalledTimes(1);
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(await rowDrawn("reply:c-3"));
    } finally {
      next.mockRestore();
    }
  });
}

function KeyedThreads({
  editLabels,
  setPriority,
}: {
  readonly editLabels: () => void;
  readonly setPriority: () => void;
}): ReactNode {
  const { hash, pathname, search } = useLocation();
  const route = parseIssuePath(pathname);
  useKeymapScope("issue");
  useKeymapScope("threads");
  useKeymap("issue", [
    { effect: "moves the reader", id: "labels", keys: "l", label: "Edit labels", run: editLabels },
    {
      effect: "moves nothing",
      id: "priority",
      keys: ["0", "1", "2", "3"],
      label: "Set the priority",
      run: setPriority,
    },
  ]);
  const shown = use(PanelShown) && route?.kind === "threads";
  return (
    <>
      <p data-testid="address">{pathname}</p>
      <p data-testid="place">{`${pathname}${search}${hash}`}</p>
      <PanelShown value={shown}>
        <ThreadsTab
          issueKey={ISSUE.key}
          priorities={ISSUE}
          record={route?.kind === "threads" ? route.record : undefined}
          title={ISSUE.title}
        />
      </PanelShown>
    </>
  );
}

function PageMain({ children }: { readonly children: ReactNode }): ReactNode {
  const main = useRef<HTMLElement>(null);
  useFocusAfterPress(main);
  return (
    <main ref={main} tabIndex={-1}>
      {children}
    </main>
  );
}

function BareMain({ children }: { readonly children: ReactNode }): ReactNode {
  return <main tabIndex={-1}>{children}</main>;
}

const windowWidth = window.innerWidth;

function viewportOf(shown: Window): { setViewport(size: { width: number }): void } {
  return (shown as unknown as { happyDOM: { setViewport(size: { width: number }): void } })
    .happyDOM;
}

async function drawKeyedThreads(
  width: number,
  {
    alone = [],
    anchored = false,
    asks = [],
    comments,
    main: Main = BareMain,
    record,
    retry,
    search = "",
    shown = true,
    unread = [],
  }: {
    readonly alone?: readonly (ReturnType<typeof othersAsk> | ReturnType<typeof decisionAsk>)[];
    readonly anchored?: boolean;
    readonly asks?: readonly (ReturnType<typeof othersAsk> | ReturnType<typeof decisionAsk>)[];
    readonly comments?: CommentThreadPage["threads"];
    readonly main?: typeof PageMain;
    readonly record?: string;
    readonly retry?: number;
    readonly search?: string;
    readonly shown?: boolean;
    readonly unread?: readonly string[];
  } = {}
) {
  const real = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return this.hasAttribute("data-issue-threads") ? width : (real?.get?.call(this) ?? 0);
    },
  });
  viewportOf(window).setViewport({ width });
  const fourth = commentThread("c-4", 4);
  const third = commentThread("c-3", 3);
  const client = seededClient({
    comments: comments ?? [
      commentThread("c-5", 5),
      { ...fourth, comment: { ...fourth.comment, body: "Only the fourth says cabbage" } },
      anchored ? { ...third, comment: { ...third.comment, anchor: SPEC_ANCHOR } } : third,
    ],
  });
  readSeeds(client);
  client.setQueryData(issueQuery(ISSUE.key).queryKey, {
    artifacts: [SPEC_DOCUMENT],
    closed_at: null,
    key: ISSUE.key,
    title: ISSUE.title,
  } as unknown as IssueDetails);
  client.setQueryData(["subscribers", ISSUE.key], { rows: [] });
  const readThread = (id: string) => {
    const read = commentBody as unknown as CommentRead;
    client.setQueryData(commentQuery(id).queryKey, {
      ...read,
      comment: { ...read.comment, id, issue_key: ISSUE.key },
    });
  };
  for (const id of ["c-5", "c-4", "c-3", "c-old"]) if (!unread.includes(id)) readThread(id);
  client.setQueryData(issueAskThreadsQuery(ISSUE.key).queryKey, page([...asks], false));
  const readAsk = (id: string) => {
    const ask = asks.find((each) => each.id === id);
    if (ask !== undefined) client.setQueryData(askThreadQuery(id).queryKey, { ...ask.thread, ask });
  };
  for (const ask of asks) if (!unread.includes(ask.id)) readAsk(ask.id);
  const alonePost = commentBody as unknown as CommentRead;
  const farRead: CommentRead = {
    ...alonePost,
    comment: { ...alonePost.comment, anchor: SPEC_ANCHOR, id: "c-far", issue_key: ISSUE.key },
  };
  const aloneRead = (id: string) => {
    const ask = alone.find((each) => each.id === id);
    return ask === undefined ? undefined : ({ ...ask.thread, ask } as unknown as AskRead);
  };
  for (const ask of alone) client.setQueryData(askQuery(ask.id).queryKey, aloneRead(ask.id));
  if (retry !== undefined) {
    client.setDefaultOptions({
      queries: { ...client.getDefaultOptions().queries, retry, retryDelay: 0 },
    });
  }
  client.setQueryData(commentQuery("c-far").queryKey, farRead);
  const documentReads = [
    spyOn(api, "getArtifact").mockReturnValue(new Promise(() => {})),
    spyOn(api, "getArtifactText").mockReturnValue(new Promise(() => {})),
  ];
  const aloneReads =
    alone.length === 0
      ? []
      : [
          spyOn(api, "getAsk").mockImplementation(
            async (id) => aloneRead(id) ?? Promise.reject(absent())
          ),
          spyOn(api, "getComment").mockImplementation(async (id) =>
            id === "c-far" ? farRead : Promise.reject(absent())
          ),
          spyOn(api, "getHandoff").mockRejectedValue(absent()),
        ];
  const editLabels = jest.fn();
  const setPriority = jest.fn();
  const { unmount } = render(
    <MemoryRouter
      initialEntries={[
        `/issues/${ISSUE.key}/threads${record === undefined ? "" : `/${record}`}?threads=1${search}`,
      ]}
    >
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <Main>
            <PanelShown value={shown}>
              <KeyedThreads editLabels={editLabels} setPriority={setPriority} />
            </PanelShown>
          </Main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  if (comments === undefined && (record === undefined || width >= 1_000)) {
    await rowDrawn("reply:c-3");
  }
  return {
    client,
    editLabels,
    focused: () =>
      document.activeElement?.getAttribute("data-inbox-row") ??
      document.activeElement?.getAttribute("data-testid") ??
      document.activeElement?.tagName,
    opened: () => parseIssuePath(screen.getByTestId("address").textContent ?? ""),
    place: () => screen.getByTestId("place").textContent,
    readAsk: (id: string) => act(() => readAsk(id)),
    readThread: (id: string) => act(() => readThread(id)),
    restore: () => {
      if (real !== undefined) Object.defineProperty(HTMLElement.prototype, "clientWidth", real);
      act(() => viewportOf(window).setViewport({ width: windowWidth }));
      for (const spy of [...aloneReads, ...documentReads]) spy.mockRestore();
    },
    setPriority,
    unmount,
    user: userEvent.setup(),
  };
}

function openThread(record?: string): IssueRoute {
  return { key: ISSUE.key, kind: "threads", ...(record === undefined ? {} : { record }) };
}

const SPEC_DOCUMENT = {
  id: "spec-1",
  issue_key: ISSUE.key,
  kind: "doc",
  primary: true,
  project: "ACME",
  session_id: null,
  slug: "spec",
};

const SPEC_ANCHOR = {
  artifact_id: SPEC_DOCUMENT.id,
  block_id: null,
  mark_id: "mark-1",
  orphaned: false,
  quote: "the quoted words",
  version: 1,
};

function decisionAsk(id: string, minute: number, artifact: string) {
  return {
    ...askWithOptions(id, minute),
    block_artifact: { id: artifact, primary: true, slug: "spec" },
    block_id: "decide",
  };
}

for (const section of ["Mine", "Agents"]) {
  test(`beside the list, the open thread stays under its stale line when the reader goes to ${section} and neither the list's comments nor the thread's own next read gets an answer`, async () => {
    const page = await drawKeyedThreads(1_440, { record: "c-4" });
    page.client.removeQueries({
      queryKey: issueCommentThreadsQuery(ISSUE.key, undefined, "none").queryKey,
    });
    const reads = spyOn(api, "listCommentThreads").mockRejectedValue(unavailable());
    restores.push(
      reads,
      spyOn(api, "getAsk").mockRejectedValue(absent()),
      spyOn(api, "getComment").mockRejectedValue(unavailable()),
      spyOn(api, "getHandoff").mockRejectedValue(absent()),
      spyOn(api, "getMessage").mockRejectedValue(absent()),
      spyOn(api, "listAskThreads").mockResolvedValue(NO_THREADS),
      spyOn(api, "listHandoffs").mockResolvedValue([]),
      spyOn(api, "listMessageThreads").mockResolvedValue(NO_THREADS)
    );
    const says = () => screen.queryByTestId("inbox-pane-scroller")?.textContent ?? "no pane";
    const words = "The list should name";
    const gone: string[] = [];
    const watch = new MutationObserver(() => {
      if (!says().includes(words)) gone.push(says());
    });
    try {
      await waitFor(() => expect(says()).toContain(words));
      const box = await screen.findByRole("textbox", { name: "Reply" });
      watch.observe(document.body, { childList: true, subtree: true });
      await page.user.click(screen.getByRole("button", { name: section }));
      await waitFor(() => expect(reads).toHaveBeenCalled());
      expect(await screen.findByText("Couldn't load some of this issue's threads.")).toBeVisible();
      await act(() => page.client.invalidateQueries({ queryKey: commentQuery("c-4").queryKey }));
      expect(
        await screen.findByText("Could not refresh this thread. Showing what was last loaded.")
      ).toBeVisible();
      expect(page.opened()).toEqual(openThread("c-4"));
      expect(gone).toEqual([]);
      expect(box).toBeVisible();
    } finally {
      watch.disconnect();
      page.restore();
    }
  });
}

// SLOW(>=2s): it opens three threads beside the list with the keys.
test("beside the list, the Inbox's keys walk the threads, enter the open one and its reply box, and come back to its row", async () => {
  const page = await drawKeyedThreads(1_440);
  try {
    const { user } = page;
    await waitFor(() => expect(page.opened()).toEqual(openThread("c-5")));
    await user.keyboard("jk");
    expect(page.opened()).toEqual(openThread("c-5"));
    expect(page.focused(), "j and k with the focus on nothing").toBe("BODY");
    const opened = await rowDrawn("reply:c-5");
    act(() => opened.focus());
    await user.keyboard("jj");
    expect(page.opened()).toEqual(openThread("c-3"));
    await user.keyboard("j");
    expect(page.opened(), "j on the last thread").toEqual(openThread("c-3"));
    await user.keyboard("k");
    expect(page.opened()).toEqual(openThread("c-4"));
    await user.keyboard("{ArrowUp}");
    expect(page.opened(), "ArrowUp in the list").toEqual(openThread("c-5"));
    await user.keyboard("{ArrowDown}");
    expect(page.opened(), "ArrowDown in the list").toEqual(openThread("c-4"));
    expect(page.focused()).toBe("reply:c-4");

    await user.keyboard("l");
    expect(page.focused()).toBe("inbox-pane-scroller");
    expect(page.editLabels).not.toHaveBeenCalled();
    await user.keyboard("{Escape}");
    expect(page.focused()).toBe("reply:c-4");
    await user.keyboard("{Escape}");
    expect(page.focused()).toBe("BODY");
    await user.keyboard("l");
    expect(page.focused(), "l on the page's body with a thread open").toBe("inbox-pane-scroller");
    expect(page.editLabels).not.toHaveBeenCalled();

    await user.keyboard("r");
    const box = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    expect(document.activeElement).toBe(box);
    await user.keyboard("{Escape}");
    expect(page.focused(), "Escape in an empty reply box").toBe("reply:c-4");
    await user.keyboard("r");
    expect(document.activeElement).toBe(box);
    await user.keyboard("jkrolfy{Escape}");
    expect(box.value).toBe("jkrolfy");
    expect(page.focused()).toBe("reply:c-4");
    expect(page.opened()).toEqual(openThread("c-4"));
  } finally {
    page.restore();
  }
});

// SLOW(>=2s): it opens and leaves two threads in the list's place with the keys.
test("in the single-item layout, j and k move the focus, Enter and r open the focused thread, and Escape comes back to its row", async () => {
  const page = await drawKeyedThreads(700);
  try {
    const { user } = page;
    await user.keyboard("jjk{ArrowDown}");
    expect(page.focused()).toBe("reply:c-4");
    expect(page.opened()).toEqual(openThread());
    await user.keyboard("{Enter}");
    expect(page.opened()).toEqual(openThread("c-4"));
    await waitFor(() => expect(page.focused()).toBe("inbox-pane-scroller"));
    await user.keyboard("j");
    expect(page.opened()).toEqual(openThread("c-3"));
    await waitFor(() => expect(page.focused()).toBe("inbox-pane-scroller"));
    await user.keyboard("{Escape}");
    expect(page.opened()).toEqual(openThread());
    await waitFor(() => expect(page.focused()).toBe("reply:c-3"));
    await user.keyboard("kr");
    expect(page.opened()).toEqual(openThread("c-4"));
    await waitFor(() =>
      expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "Reply" }))
    );
  } finally {
    page.restore();
  }
});

const ARROW_SPOT = { clientX: 20, clientY: 20 };

async function pressTheArrow(user: UserEvent): Promise<void> {
  const arrow = await screen.findByRole("button", { name: "Back to the issue's threads" });
  await user.pointer({ coords: ARROW_SPOT, keys: "[MouseLeft]", target: arrow });
}

function drawOutsideButton(): { readonly button: HTMLElement; readonly pressed: () => number } {
  const pressed = jest.fn();
  render(
    <button onClick={pressed} type="button">
      Outside
    </button>
  );
  return {
    button: screen.getByRole("button", { name: "Outside" }),
    pressed: () => pressed.mock.calls.length,
  };
}

test("in the single-item layout, a press at the back arrow's spot within a second of the arrow, once the Threads tab is gone, acts on the button there", async () => {
  const page = await drawKeyedThreads(700, { record: "c-4" });
  try {
    const outside = drawOutsideButton();
    await pressTheArrow(page.user);
    expect(page.opened()).toEqual(openThread());
    page.unmount();
    await page.user.pointer({ coords: ARROW_SPOT, keys: "[MouseLeft]", target: outside.button });
    expect(outside.pressed()).toBe(1);
  } finally {
    page.restore();
  }
});

test("in the single-item layout, after the back arrow and a right press at its spot, which makes no click, Enter on another button acts on it", async () => {
  const page = await drawKeyedThreads(700, { record: "c-4" });
  try {
    const outside = drawOutsideButton();
    await pressTheArrow(page.user);
    expect(page.opened()).toEqual(openThread());
    await page.user.pointer({ coords: ARROW_SPOT, keys: "[MouseRight]", target: outside.button });
    expect(outside.pressed()).toBe(0);
    act(() => outside.button.focus());
    await page.user.keyboard("{Enter}");
    expect(outside.pressed()).toBe(1);
  } finally {
    page.restore();
  }
});

test("the keys of Threads do nothing while another tab of the issue is shown", async () => {
  const page = await drawKeyedThreads(1_440, { shown: false });
  try {
    await page.user.keyboard("jfo");
    expect(page.opened()).toEqual(openThread());
    expect(page.focused()).toBe("BODY");
    await page.user.keyboard("l");
    expect(page.editLabels).toHaveBeenCalledTimes(1);
  } finally {
    page.restore();
  }
});

test("Escape from the search box goes to the first row left when the search hides the open thread", async () => {
  const page = await drawKeyedThreads(1_440);
  try {
    const { user } = page;
    await waitFor(() => expect(page.opened()).toEqual(openThread("c-5")));
    await user.keyboard("jk");
    expect(page.opened()).toEqual(openThread("c-5"));
    await user.keyboard("f");
    const search = screen.getByRole("searchbox", { name: "Search threads" });
    expect(document.activeElement).toBe(search);
    await user.keyboard("cabbage");
    await waitFor(() => expect(document.querySelector('[data-inbox-row="reply:c-5"]')).toBeNull());
    await user.keyboard("{Escape}");
    expect(page.focused()).toBe("reply:c-4");
    expect(page.opened()).toEqual(openThread("c-5"));
    await user.keyboard("l");
    expect(page.focused()).toBe("inbox-pane-scroller");
    expect(page.editLabels).not.toHaveBeenCalled();
  } finally {
    page.restore();
  }
});

test("a reply box drawn before its thread's read takes the letters typed at once, and keeps them and the caret when the read lands", async () => {
  const held = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  const page = await drawKeyedThreads(1_440, { unread: ["c-4"] });
  try {
    const { user } = page;
    await user.click(await rowDrawn("reply:c-4"));
    await user.keyboard("r");
    expect(page.opened()).toEqual(openThread("c-4"));
    const box = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    expect(document.activeElement).toBe(box);
    await user.keyboard("jk");
    expect(page.opened()).toEqual(openThread("c-4"));
    expect(box.value).toBe("jk");
    page.readThread("c-4");
    expect(screen.getByRole("textbox", { name: "Reply" })).toBe(box);
    expect(document.activeElement).toBe(box);
    expect(box.value).toBe("jk");
  } finally {
    held.mockRestore();
    page.restore();
  }
});

test("a listed question opened on arrival and walked past and back before its read lands takes no caret, also when the read lands", async () => {
  const held = spyOn(api, "getAsk").mockReturnValue(new Promise(() => {}));
  const page = await drawKeyedThreads(1_440, { asks: [othersAsk("ask-1", 6)], unread: ["ask-1"] });
  try {
    const { user } = page;
    await rowDrawn("ask-1");
    await waitFor(() => expect(page.opened()).toEqual(openThread("ask-1")));
    expect(document.activeElement, "on arrival").not.toBe(
      screen.getByRole("textbox", { name: "Your answer" })
    );
    await user.keyboard("j");
    expect(page.opened()).toEqual(openThread("c-5"));
    await user.keyboard("k");
    expect(page.opened()).toEqual(openThread("ask-1"));
    const box = screen.getByRole("textbox", { name: "Your answer" });
    expect(document.activeElement).not.toBe(box);
    page.readAsk("ask-1");
    expect(screen.getByRole("textbox", { name: "Your answer" })).toBe(box);
    expect(document.activeElement, "after a walk away and back").not.toBe(box);
  } finally {
    held.mockRestore();
    page.restore();
  }
});

function heldAskReads() {
  const attempts: ReturnType<typeof Promise.withResolvers<AskRead>>[] = [];
  const spy = spyOn(api, "getAsk").mockImplementation(() => {
    const attempt = Promise.withResolvers<AskRead>();
    attempts.push(attempt);
    return attempt.promise;
  });
  const answer = async (at: number, error: Error) => {
    await waitFor(() => expect(attempts.length).toBeGreaterThan(at));
    await act(async () => {
      attempts[at]?.reject(error);
    });
  };
  return { answer, attempts, restore: () => spy.mockRestore() };
}

function listedCardShown(): boolean {
  return (
    document.querySelector('[data-ask-card="ask-1"]') !== null ||
    screen.queryByRole("textbox", { name: "Your answer" }) !== null ||
    screen.queryByText("Leave them out") !== null
  );
}

async function walkAwayAndBack(page: Awaited<ReturnType<typeof drawKeyedThreads>>) {
  act(() => document.querySelector<HTMLElement>('[data-inbox-row="ask-1"]')?.focus());
  await page.user.keyboard("j");
  expect(page.opened()).toEqual(openThread("c-5"));
  await page.user.keyboard("k");
  expect(page.opened()).toEqual(openThread("ask-1"));
}

for (const status of [403, 404]) {
  test(`a listed question whose read is refused with ${status} and then fails twice with 500 shows none of its card after a walk away and back while the next read is out, and the read that lands draws it`, async () => {
    const reads = heldAskReads();
    const page = await drawKeyedThreads(1_440, {
      asks: [askWithOptions("ask-1", 6)],
      retry: 2,
      unread: ["ask-1"],
    });
    try {
      await waitFor(() => expect(page.opened()).toEqual(openThread("ask-1")));
      expect(listedCardShown(), "drawn from the list at once").toBe(true);
      await reads.answer(0, new ApiError(status, { error: "refused" }));
      await reads.answer(1, new ApiError(500, { error: "failed" }));
      await reads.answer(2, new ApiError(500, { error: "failed again" }));
      await screen.findByText("Could not load this thread.");
      expect(listedCardShown(), "after the refusal and two 500s").toBe(false);
      await walkAwayAndBack(page);
      await waitFor(() => expect(reads.attempts).toHaveLength(4));
      await afterFrameAndTasks();
      expect(listedCardShown(), "while the next read is out").toBe(false);
      const ask = askWithOptions("ask-1", 6);
      await act(async () => {
        reads.attempts[3]?.resolve({ ...ask.thread, ask } as unknown as AskRead);
      });
      await waitFor(() => expect(listedCardShown()).toBe(true));
    } finally {
      reads.restore();
      page.restore();
    }
  });
}

test("a listed question whose read is refused while another thread is open shows none of its card when the reader comes back and the next read is out", async () => {
  const reads = heldAskReads();
  const page = await drawKeyedThreads(1_440, {
    asks: [askWithOptions("ask-1", 6)],
    retry: 2,
    unread: ["ask-1"],
  });
  try {
    await waitFor(() => expect(page.opened()).toEqual(openThread("ask-1")));
    expect(listedCardShown(), "drawn from the list at once").toBe(true);
    act(() => document.querySelector<HTMLElement>('[data-inbox-row="ask-1"]')?.focus());
    await page.user.keyboard("j");
    expect(page.opened()).toEqual(openThread("c-5"));
    await reads.answer(0, new ApiError(403, { error: "refused" }));
    await page.user.keyboard("k");
    expect(page.opened()).toEqual(openThread("ask-1"));
    await waitFor(() => expect(reads.attempts).toHaveLength(2));
    await afterFrameAndTasks();
    expect(listedCardShown(), "while the next read is out").toBe(false);
  } finally {
    reads.restore();
    page.restore();
  }
});

for (const failure of [
  { error: () => new ApiError(500, { error: "failed" }), name: "a 500" },
  {
    error: () => new NetworkError("/api/v1/asks/ask-1", new TypeError("Failed to fetch")),
    name: "a lost connection",
  },
]) {
  test(`a listed question whose read fails with ${failure.name} keeps its card from the list after a walk away and back`, async () => {
    const reads = heldAskReads();
    const page = await drawKeyedThreads(1_440, {
      asks: [askWithOptions("ask-1", 6)],
      retry: 2,
      unread: ["ask-1"],
    });
    try {
      await waitFor(() => expect(page.opened()).toEqual(openThread("ask-1")));
      for (const at of [0, 1, 2]) await reads.answer(at, failure.error());
      await screen.findByText("Could not load this thread.");
      expect(listedCardShown(), "after the failed read").toBe(true);
      await walkAwayAndBack(page);
      await waitFor(() => expect(reads.attempts).toHaveLength(4));
      expect(listedCardShown(), "after the walk, while the next read is out").toBe(true);
    } finally {
      reads.restore();
      page.restore();
    }
  });
}

for (const status of [403, 404, 500]) {
  const refused = status !== 500;
  test(`a listed question whose read from another view is answered ${status} and then twice 500 before any pane opens it ${refused ? "shows none of its card" : "shows its card from the list"} at its first open while the next read is out, and the read that lands draws it`, async () => {
    const listed = askWithOptions("ask-1", 6);
    const fresh = Promise.withResolvers<AskRead>();
    const detail = spyOn(api, "getAsk")
      .mockRejectedValueOnce(new ApiError(status, { error: "from another view" }))
      .mockRejectedValueOnce(new ApiError(500, { error: "failed" }))
      .mockRejectedValueOnce(new ApiError(500, { error: "failed again" }))
      .mockReturnValue(fresh.promise);
    const page = await drawKeyedThreads(1_440, {
      asks: [listed],
      record: "c-5",
      unread: [listed.id],
    });
    try {
      expect(page.opened()).toEqual(openThread("c-5"));
      expect(detail).not.toHaveBeenCalled();
      const query = askThreadQuery(listed.id);
      await act(async () => {
        const failure = await page.client
          .fetchQuery({ ...query, retry: 2, retryDelay: 0, staleTime: 0 })
          .catch((error: unknown) => error);
        expect(failure).toMatchObject({ status: 500 });
      });
      expect(detail).toHaveBeenCalledTimes(3);
      expect(page.client.getQueryState(query.queryKey)?.data).toBeUndefined();
      await page.user.keyboard("k");
      expect(page.opened()).toEqual(openThread(listed.id));
      await waitFor(() => expect(detail).toHaveBeenCalledTimes(4));
      await afterFrameAndTasks();
      expect(listedCardShown(), "at the first open, while the next read is out").toBe(!refused);
      await act(async () => {
        fresh.resolve({
          ...listed.thread,
          ask: { ...listed, question: "A question the reader may now see" },
        } as unknown as AskRead);
      });
      await waitFor(() =>
        expect(document.querySelector('[data-ask-card="ask-1"]')?.textContent).toContain(
          "A question the reader may now see"
        )
      );
    } finally {
      detail.mockRestore();
      page.restore();
    }
  });
}

for (const status of [403, 404]) {
  test(`a listed question refused ${status} and then twice 500 before any pane opens it, then written into the cache only from an older Inbox row that is gone again, shows none of its card at its first open while the next read is out`, async () => {
    const listed = askWithOptions("ask-1", 6);
    const fresh = Promise.withResolvers<AskRead>();
    const detail = spyOn(api, "getAsk")
      .mockRejectedValueOnce(new ApiError(status, { error: "from another view" }))
      .mockRejectedValueOnce(new ApiError(500, { error: "failed" }))
      .mockRejectedValueOnce(new ApiError(500, { error: "failed again" }))
      .mockReturnValue(fresh.promise);
    const page = await drawKeyedThreads(1_440, {
      asks: [listed],
      record: "c-5",
      unread: [listed.id],
    });
    try {
      const query = askThreadQuery(listed.id);
      page.client.setQueryDefaults(query.queryKey, { gcTime: 400 });
      await act(async () => {
        const failure = await page.client
          .fetchQuery({ ...query, retry: 2, retryDelay: 0, staleTime: 0 })
          .catch((error: unknown) => error);
        expect(failure).toMatchObject({ status: 500 });
      });
      const seed = { ...listed.thread, ask: listed } as unknown as AskRead;
      const requests = jest.fn(() => fresh.promise);
      const inbox = renderHook(
        () => useAskThreadRead({ ask: listed, getAskThread: requests, initialThread: seed }),
        within(page.client)
      );
      expect(page.client.getQueryState(query.queryKey)).toMatchObject({
        data: seed,
        dataUpdateCount: 1,
        errorUpdateCount: 1,
      });
      expect(requests).not.toHaveBeenCalled();
      inbox.unmount();
      await waitFor(() => expect(page.client.getQueryState(query.queryKey)).toBeUndefined(), {
        timeout: 3_000,
      });
      expect(detail).toHaveBeenCalledTimes(3);
      await page.user.keyboard("k");
      expect(page.opened()).toEqual(openThread(listed.id));
      await waitFor(() => expect(detail).toHaveBeenCalledTimes(4));
      await afterFrameAndTasks();
      expect(listedCardShown(), "at the first open, while the next read is out").toBe(false);
      await act(async () => {
        fresh.resolve({
          ...listed.thread,
          ask: { ...listed, question: "A question the reader may now see" },
        } as unknown as AskRead);
      });
      await waitFor(() =>
        expect(document.querySelector('[data-ask-card="ask-1"]')?.textContent).toContain(
          "A question the reader may now see"
        )
      );
    } finally {
      detail.mockRestore();
      page.restore();
    }
  });
}

test("r on a thread whose read is slow puts the caret in its reply box at once, and the box keeps it when the read lands", async () => {
  const held = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  const page = await drawKeyedThreads(1_440, { unread: ["c-4"] });
  try {
    const row = await rowDrawn("reply:c-4");
    act(() => row.focus());
    await page.user.keyboard("r");
    const box = screen.getByRole("textbox", { name: "Reply" });
    expect(document.activeElement).toBe(box);
    page.readThread("c-4");
    expect(screen.getByRole("textbox", { name: "Reply" })).toBe(box);
    expect(document.activeElement).toBe(box);
  } finally {
    held.mockRestore();
    page.restore();
  }
});

test("Enter on a listed question whose read is slow puts the caret in its answer box at once, and the box keeps it and the letters when the read lands", async () => {
  const held = spyOn(api, "getAsk").mockReturnValue(new Promise(() => {}));
  const page = await drawKeyedThreads(700, { asks: [othersAsk("ask-1", 6)], unread: ["ask-1"] });
  try {
    await rowDrawn("ask-1");
    await page.user.keyboard("j{Enter}jk");
    expect(page.opened()).toEqual(openThread("ask-1"));
    const box = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Your answer" });
    expect(document.activeElement).toBe(box);
    expect(box.value).toBe("jk");
    page.readAsk("ask-1");
    expect(screen.getByRole("textbox", { name: "Your answer" })).toBe(box);
    expect(document.activeElement).toBe(box);
    expect(box.value).toBe("jk");
  } finally {
    held.mockRestore();
    page.restore();
  }
});

test("r reaches the reply box of an open thread that the list has not loaded", async () => {
  const others = [
    spyOn(api, "getAsk").mockRejectedValue(absent()),
    spyOn(api, "getHandoff").mockRejectedValue(absent()),
  ];
  const page = await drawKeyedThreads(1_440, { record: "c-old" });
  try {
    const box = await screen.findByRole("textbox", { name: "Reply" });
    await page.user.keyboard("r");
    expect(document.activeElement).toBe(box);
  } finally {
    for (const spy of others) spy.mockRestore();
    page.restore();
  }
});

test("in the single-item layout, Enter opens a question at its answer box", async () => {
  const page = await drawKeyedThreads(700, { asks: [othersAsk("ask-1", 6)] });
  try {
    await rowDrawn("ask-1");
    await page.user.keyboard("j{Enter}");
    expect(page.opened()).toEqual(openThread("ask-1"));
    await waitFor(() =>
      expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "Your answer" }))
    );
  } finally {
    page.restore();
  }
});

test("Escape from a question's answer box goes to its row beside the list, and types nothing", async () => {
  const page = await drawKeyedThreads(1_440, { asks: [othersAsk("ask-1", 6)] });
  try {
    await rowDrawn("ask-1");
    await waitFor(() => expect(page.opened()).toEqual(openThread("ask-1")));
    await page.user.keyboard("jk{Enter}");
    const box = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Your answer" });
    expect(document.activeElement).toBe(box);
    await page.user.keyboard("jk{Escape}");
    expect(page.focused()).toBe("ask-1");
    expect(box.value).toBe("jk");
    expect(page.opened()).toEqual(openThread("ask-1"));
  } finally {
    page.restore();
  }
});

test.each([
  { focus: "ask-1", layout: "beside the list, goes to its row", width: 1_440 },
  { focus: "TEXTAREA", layout: "in the single-item layout, keeps the caret", width: 700 },
])(
  "Escape in an answered question's Reply box, $layout, and keeps the words",
  async ({ focus, width }) => {
    const page = await drawKeyedThreads(width, {
      asks: [{ ...othersAsk("ask-1", 6), state: "answered" }],
      record: "ask-1",
    });
    try {
      const box = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
      await page.user.click(box);
      await page.user.keyboard("jkrolfyh{Escape}");
      expect(page.focused()).toBe(focus);
      expect(box.isConnected).toBe(true);
      expect(box.value).toBe("jkrolfyh");
      expect(page.opened()).toEqual(openThread("ask-1"));
    } finally {
      page.restore();
    }
  }
);

test("a thread's read that lands after the reader left its reply box for the search box and came back to the row leaves the caret on the row", async () => {
  const held = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  const page = await drawKeyedThreads(1_440, { unread: ["c-4"] });
  try {
    const row = await rowDrawn("reply:c-4");
    act(() => row.focus());
    await page.user.keyboard("or");
    act(() => screen.getByRole("searchbox", { name: "Search threads" }).focus());
    act(() => row.focus());
    page.readThread("c-4");
    await screen.findByRole("textbox", { name: "Reply" });
    expect(page.focused()).toBe("reply:c-4");
  } finally {
    held.mockRestore();
    page.restore();
  }
});

test.each([
  { layout: "beside the list", width: 1_440 },
  { layout: "in the single-item layout", width: 700 },
])(
  "y on a question's row copies that question's address and shows it, $layout",
  async ({ width }) => {
    const page = await drawKeyedThreads(width, { asks: [othersAsk("ask-1", 6)] });
    try {
      const row = await rowDrawn("ask-1");
      act(() => row.focus());
      await page.user.keyboard("y");
      expect(page.opened()).toEqual(openThread("ask-1"));
      await waitFor(async () => expect(await navigator.clipboard.readText()).toContain("ask-1"));
    } finally {
      page.restore();
    }
  }
);

test.each([
  { layout: "beside the list", width: 1_440 },
  { layout: "in the single-item layout", width: 700 },
])(
  "a digit on a question's row picks an answer and leaves the issue's priority alone, $layout",
  async ({ width }) => {
    const page = await drawKeyedThreads(width, { asks: [askWithOptions("ask-1", 6)] });
    try {
      const row = await rowDrawn("ask-1");
      act(() => row.focus());
      if (width >= 1_000) await waitFor(() => expect(page.opened()).toEqual(openThread("ask-1")));
      await page.user.keyboard("7");
      expect(page.opened(), "a digit past the last option").toEqual(
        width < 1_000 ? openThread() : openThread("ask-1")
      );
      await page.user.keyboard("2");
      expect(page.opened()).toEqual(openThread("ask-1"));
      const second = () => screen.getByRole<HTMLInputElement>("radio", { name: /Keep them/ });
      await waitFor(() => expect(second().checked).toBe(true));
      expect(page.setPriority).not.toHaveBeenCalled();
      expect(page.focused()).toBe(width < 1_000 ? "inbox-pane-scroller" : "ask-1");
      await page.user.keyboard("1");
      expect(second().checked).toBe(false);
      expect(page.setPriority).not.toHaveBeenCalled();
      if (width < 1_000) return;
      act(() => screen.getByRole("button", { name: "New thread" }).focus());
      await page.user.keyboard("1");
      expect(page.setPriority).toHaveBeenCalledTimes(1);
    } finally {
      page.restore();
    }
  }
);

test("in the single-item layout, j from the Next button opens the next thread and leaves the focus on the button", async () => {
  const page = await drawKeyedThreads(700, { record: "c-5" });
  try {
    const next = await screen.findByRole("button", { name: /^next/i });
    act(() => next.focus());
    await page.user.keyboard("j");
    expect(page.opened()).toEqual(openThread("c-4"));
    await screen.findByRole("textbox", { name: "Reply" });
    expect(document.activeElement).toBe(next);
  } finally {
    page.restore();
  }
});

test.each([
  { layout: "beside the list", width: 1_440 },
  { layout: "in the single-item layout", width: 700 },
])("the digit after a question's last option picks Other, $layout", async ({ width }) => {
  const page = await drawKeyedThreads(width, { asks: [askWithOptions("ask-1", 6)] });
  try {
    const row = await rowDrawn("ask-1");
    act(() => row.focus());
    await page.user.keyboard("3");
    expect(page.opened()).toEqual(openThread("ask-1"));
    await waitFor(() =>
      expect(screen.getByRole<HTMLInputElement>("radio", { name: /other/i }).checked).toBe(true)
    );
    expect(page.setPriority).not.toHaveBeenCalled();
  } finally {
    page.restore();
  }
});

describe("o opens the document an item lives in", () => {
  const LAYOUTS: { layout: string; width: number }[] = [
    { layout: "beside the list", width: 1_440 },
    { layout: "in the single-item layout", width: 700 },
  ];

  test.each(LAYOUTS)(
    "o on a question and a comment in no document opens nothing and keeps the focus on the row, $layout",
    async ({ width }) => {
      const page = await drawKeyedThreads(width, { asks: [othersAsk("ask-1", 6)] });
      try {
        for (const id of ["ask-1", "reply:c-3"]) {
          const row = await rowDrawn(id);
          act(() => row.focus());
          const before = page.place();
          await page.user.keyboard("o");
          expect(page.place(), `o on ${id}`).toBe(before);
          expect(page.focused()).toBe(id);
        }
      } finally {
        page.restore();
      }
    }
  );

  test.each(LAYOUTS)(
    "o opens the spec at a decision of it and at a comment on its words, and a decision of a document the issue does not hold at the decision's own address, $layout",
    async ({ width }) => {
      for (const [id, place] of [
        ["ask-1", `/issues/${ISSUE.key}/spec#b-decide`],
        ["reply:c-3", `/issues/${ISSUE.key}/spec?comment=c-3`],
        ["ask-2", `/issues/${ISSUE.key}/asks/ask-2`],
      ] as const) {
        const page = await drawKeyedThreads(width, {
          anchored: true,
          asks: [decisionAsk("ask-1", 6, SPEC_DOCUMENT.id), decisionAsk("ask-2", 2, "other-1")],
        });
        try {
          const row = await rowDrawn(id);
          act(() => row.focus());
          await page.user.keyboard("o");
          expect(page.place(), `o on ${id}`).toBe(place);
        } finally {
          page.unmount();
          page.restore();
        }
      }
    }
  );

  test("beside the list, o in the open decision's thread opens the spec at its block", async () => {
    const page = await drawKeyedThreads(1_440, {
      asks: [decisionAsk("ask-1", 6, SPEC_DOCUMENT.id)],
    });
    try {
      await page.user.click(await rowDrawn("ask-1"));
      await waitFor(() => expect(page.opened()).toEqual(openThread("ask-1")));
      act(() => screen.getByTestId("inbox-pane-scroller").focus());
      await page.user.keyboard("o");
      expect(page.place()).toBe(`/issues/${ISSUE.key}/spec#b-decide`);
    } finally {
      page.unmount();
      page.restore();
    }
  });

  test.each(LAYOUTS)(
    "o in a decision, a question and a comment opened by their address that the list has not loaded follows the same rule as on their rows, $layout",
    async ({ width }) => {
      for (const [record, place] of [
        ["ask-9", `/issues/${ISSUE.key}/spec#b-decide`],
        ["ask-8", undefined],
        ["c-far", `/issues/${ISSUE.key}/spec?comment=c-far`],
      ] as const) {
        const page = await drawKeyedThreads(width, {
          alone: [decisionAsk("ask-9", 1, SPEC_DOCUMENT.id), othersAsk("ask-8", 2)],
          record,
        });
        try {
          const scroller = await screen.findByTestId("inbox-pane-scroller");
          expect(document.querySelector(`[data-inbox-row$="${record}"]`)).toBeNull();
          act(() => scroller.focus());
          const before = page.place();
          await page.user.keyboard("o");
          expect(page.place(), `o in ${record}`).toBe(place ?? before);
        } finally {
          page.unmount();
          page.restore();
        }
      }
    }
  );
});

test("a digit on another row than the open question's picks the open question's option and sets no priority", async () => {
  const page = await drawKeyedThreads(1_440, {
    asks: [askWithOptions("ask-1", 6), askWithOptions("ask-2", 2)],
  });
  try {
    const row = await rowDrawn("ask-1");
    act(() => row.focus());
    await page.user.keyboard("2");
    const keep = () => screen.getByRole<HTMLInputElement>("radio", { name: /Keep them/ });
    await waitFor(() => expect(keep().checked).toBe(true));
    const leave = () => screen.getByRole<HTMLInputElement>("radio", { name: /Leave them out/ });
    const comment = await rowDrawn("reply:c-4");
    act(() => comment.focus());
    await page.user.keyboard("1");
    expect(page.opened()).toEqual(openThread("ask-1"));
    await waitFor(() => expect(leave().checked, "the open question's answer").toBe(true));
    expect(page.setPriority, "a thread without options").not.toHaveBeenCalled();
    const other = await rowDrawn("ask-2");
    act(() => other.focus());
    await page.user.keyboard("2");
    expect(page.opened()).toEqual(openThread("ask-1"));
    await waitFor(() => expect(keep().checked).toBe(true));
    expect(page.setPriority).not.toHaveBeenCalled();
  } finally {
    page.restore();
  }
});

test("once the open thread has left the list, j and k go on from the place where it stood", async () => {
  const page = await drawKeyedThreads(1_440);
  try {
    const { user } = page;
    await waitFor(() => expect(page.opened()).toEqual(openThread("c-5")));
    await user.keyboard("j");
    expect(page.opened()).toEqual(openThread("c-4"));
    await user.keyboard("fFiller");
    await waitFor(() => expect(document.querySelector('[data-inbox-row="reply:c-4"]')).toBeNull());
    const scroller = screen.getByTestId("inbox-pane-scroller");
    act(() => scroller.focus());
    await user.keyboard("j");
    expect(page.opened()).toEqual(openThread("c-3"));
  } finally {
    page.restore();
  }
});

test("with the focus in the list, the open question's own keys act on it", async () => {
  const page = await drawKeyedThreads(1_440, { asks: [othersAsk("ask-1", 6)] });
  try {
    const row = await rowDrawn("ask-1");
    await waitFor(() => expect(page.opened()).toEqual(openThread("ask-1")));
    act(() => row.focus());
    await page.user.keyboard("jk");
    expect(page.focused()).toBe("ask-1");
    expect(screen.queryByRole("dialog")).toBeNull();
    await page.user.keyboard("n");
    expect(await screen.findByRole("dialog", { name: /declin/i })).not.toBeNull();
  } finally {
    page.restore();
  }
});

async function drawFromPageMain(width: number) {
  const page = await drawKeyedThreads(width, { asks: [othersAsk("ask-1", 6)], record: "ask-1" });
  await screen.findByRole("textbox", { name: "Your answer" });
  act(() => landOnPageMain(document.querySelector("main")));
  expect(page.focused()).toBe("MAIN");
  return page;
}

test("Enter goes to the open question's answer box from the page's main part, where a link lands", async () => {
  const page = await drawFromPageMain(1_440);
  try {
    await page.user.keyboard("{Enter}");
    expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "Your answer" }));
  } finally {
    page.restore();
  }
});

test("the open question's own keys act from the page's main part", async () => {
  const page = await drawFromPageMain(1_440);
  try {
    await page.user.keyboard("n");
    expect(await screen.findByRole("dialog", { name: /declin/i })).not.toBeNull();
  } finally {
    page.restore();
  }
});

test("in the single-item layout, Escape goes back to the list from the page's main part", async () => {
  const page = await drawFromPageMain(700);
  try {
    await page.user.keyboard("{Escape}");
    expect(page.opened()).toEqual(openThread());
  } finally {
    page.restore();
  }
});

test("in the single-item layout, a new thread sent from the keyboard takes the focus once its slow read draws it, from the page's main part", async () => {
  const written = commentBody as unknown as CommentRead;
  answerRequests(http.get("/api/v1/*", () => new Promise<never>(() => {})));
  const create = spyOn(api, "createComment").mockResolvedValue({
    ...written.comment,
    id: "c-new",
    issue_key: ISSUE.key,
  });
  const page = await drawKeyedThreads(700, { main: PageMain });
  try {
    await page.user.click(screen.getByRole("button", { name: "New thread" }));
    await page.user.type(await screen.findByRole("textbox", { name: "Comment" }), "Check it.");
    act(() => screen.getByRole("button", { name: "Send" }).focus());
    await page.user.keyboard("{Enter}");
    await waitFor(() => expect(page.opened()).toEqual(openThread("c-new")));
    await act(afterFrameAndTasks);
    expect(page.focused()).toBe("MAIN");
    page.readThread("c-new");
    await waitFor(() => expect(page.focused()).toBe("inbox-pane-scroller"));
    await page.user.keyboard("{Escape}");
    expect(page.opened()).toEqual(openThread());
  } finally {
    create.mockRestore();
    page.restore();
  }
});

test("beside the list, o on another thread in no document leaves the open thread as it is", async () => {
  const page = await drawKeyedThreads(1_440);
  try {
    await waitFor(() => expect(page.opened()).toEqual(openThread("c-5")));
    await page.user.keyboard("jk");
    expect(page.opened()).toEqual(openThread("c-5"));
    const other = await rowDrawn("reply:c-3");
    act(() => other.focus());
    await page.user.keyboard("o");
    expect(page.opened()).toEqual(openThread("c-5"));
    expect(page.focused()).toBe("reply:c-3");
  } finally {
    page.restore();
  }
});

const KEY_ROWS = [
  { keys: "{Escape}", name: "Escape in the empty box", text: "" },
  { keys: "{Escape}{ArrowDown}", name: "Escape and ArrowDown from the empty box", text: "" },
  { keys: "{Escape}", name: "Escape in the box with text", text: "ha" },
  { keys: "{ArrowLeft}", name: "ArrowLeft in the box with text", text: "ha" },
  { keys: "{ArrowUp}", name: "ArrowUp in the box with text", text: "ha" },
  { keys: "{ArrowDown}", name: "ArrowDown in the box with text", text: "ha" },
  { keys: "{ArrowDown}", name: "ArrowDown in the empty box", text: "" },
  { keys: "{Tab}", name: "Tab in the box with text", text: "ha" },
] as const;

for (const width of [1_440, 700]) {
  for (const row of KEY_ROWS) {
    test(`${width === 700 ? "in the single layout" : "beside the list"}, ${row.name} after r does the same while the thread's read is out as after the read`, async () => {
      const after = async (held: boolean) => {
        const read = held
          ? spyOn(api, "getComment").mockReturnValue(new Promise(() => {}))
          : undefined;
        const page = await drawKeyedThreads(width, held ? { unread: ["c-4"] } : {});
        try {
          const thread = await rowDrawn("reply:c-4");
          act(() => thread.focus());
          await page.user.keyboard(
            `${width < 1_000 ? "" : "{Enter}"}r{Control>}a{/Control}{Backspace}`
          );
          await page.user.keyboard(`${row.text}${row.keys}`);
          const focused = document.activeElement;
          return {
            caret: focused instanceof HTMLTextAreaElement ? focused.selectionStart : null,
            focused: page.focused(),
            opened: page.opened(),
            value:
              screen.queryByRole<HTMLTextAreaElement>("textbox", { name: "Reply" })?.value ?? null,
          };
        } finally {
          read?.mockRestore();
          page.restore();
          cleanup();
        }
      };
      const out = await after(true);
      expect(out).toEqual(await after(false));
    });
  }
}

for (const lost of ["read again", "not read again"] as const) {
  test(`under Agents beside the list, the handoff the tab shows first stays shown and named in the address while a lost connection has its list read again, and after that list is ${lost}`, async () => {
    const again = Promise.withResolvers<HandoffSummary[]>();
    const newest = handoff("handoff-59", "2026-11-26T12:59:00Z");
    const real = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
    Object.defineProperty(HTMLElement.prototype, "clientWidth", {
      configurable: true,
      get(this: HTMLElement) {
        return this.hasAttribute("data-issue-threads") ? 1_440 : (real?.get?.call(this) ?? 0);
      },
    });
    const reads = spyOn(api, "listHandoffs");
    try {
      const read: Handoff = { ...newest, body: "{}", field_trees: {} };
      const notFound = () => HttpResponse.json({ error: "not found" }, { status: 404 });
      answerRequests(
        http.get("/api/v1/handoffs/:id", () => HttpResponse.json(read)),
        http.get("/api/v1/asks/:id", notFound),
        http.get("/api/v1/comments/:id", notFound),
        http.get("/api/v1/issues/:key/messages/:id", notFound)
      );
      const client = seededClient({ handoffs: [newest] });
      client.setQueryData(handoffQuery(newest.id).queryKey, read);
      client.setQueryData(issueQuery(ISSUE.key).queryKey, {
        closed_at: null,
        key: ISSUE.key,
        title: ISSUE.title,
      } as unknown as IssueDetails);
      render(
        <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1&section=agents`]}>
          <QueryClientProvider client={client}>
            <KeymapProvider>
              <KeyedThreads editLabels={() => undefined} setPriority={() => undefined} />
            </KeymapProvider>
          </QueryClientProvider>
        </MemoryRouter>
      );
      const address = () => screen.getByTestId("address").textContent;
      const named = `/issues/${ISSUE.key}/threads/${newest.id}`;
      const handoffShown = () =>
        document.querySelector(`[data-issue-threads-handoff="${newest.id}"]`) !== null;
      await waitFor(() => expect(address()).toBe(named));
      await waitFor(() => expect(handoffShown()).toBe(true));

      reads.mockImplementation(() => again.promise);
      const listed = () =>
        document.querySelector(`[data-inbox-row="handoff:${newest.id}"]`) !== null;
      act(() => refreshQueries(client, lostConnectionReads));
      await waitFor(() => expect(reads).toHaveBeenCalled(), { timeout: 3_000 });
      expect(listed(), "the row while the handoffs are read again").toBe(true);
      expect(address(), "while the handoffs are read again").toBe(named);
      expect(handoffShown(), "while the handoffs are read again").toBe(true);

      if (lost === "read again") await act(async () => again.resolve([newest]));
      else await act(async () => again.reject(absent()));
      await waitFor(() =>
        expect(screen.queryByText("Couldn't load some of this issue's threads.") !== null).toBe(
          lost === "not read again"
        )
      );
      expect(address(), `after the handoffs are ${lost}`).toBe(named);
      expect(handoffShown(), `after the handoffs are ${lost}`).toBe(true);
      expect(listed(), `the row after the handoffs are ${lost}`).toBe(lost === "read again");
    } finally {
      reads.mockRestore();
      if (real !== undefined) Object.defineProperty(HTMLElement.prototype, "clientWidth", real);
    }
  });
}

test.each([
  ["Keep them", "later"],
  ["Approve", "later"],
  ["Approve", "at once"],
])(
  "beside the list, the answer “%s” to the last open question, which the tab opened by itself, with the list read %s, leaves the focus on the list or its tab",
  async (pick, when) => {
    const row = askWithOptions("ask-1", 6, [pick, "Leave them out"]);
    const open: Ask = { ...row.thread.ask, id: row.id, issue_key: ISSUE.key };
    stubThreadsReads([]);
    const answeredAsk: Ask = {
      ...open,
      answer: { at: "2026-11-26T12:10:00Z", selected: [pick], text: null, user: "alice" },
      state: "answered",
    };
    const answeredRow = {
      ...row,
      answer: answeredAsk.answer,
      state: answeredAsk.state,
      thread: { ...row.thread, ask: answeredAsk },
    };
    const list = Promise.withResolvers<Awaited<ReturnType<typeof api.listAskThreads>>>();
    const listed = spyOn(api, "listAskThreads").mockReturnValue(list.promise);
    restores.push(
      listed,
      spyOn(api, "listCommentThreads").mockResolvedValue(NO_THREADS),
      spyOn(api, "listHandoffs").mockResolvedValue([]),
      spyOn(api, "getIssue").mockResolvedValue({
        closed_at: null,
        key: ISSUE.key,
        title: ISSUE.title,
      } as unknown as IssueDetails),
      spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] })
    );
    const readList = () => list.resolve({ ...NO_THREADS, threads: [answeredRow] });
    if (when === "at once") readList();
    answerAskAnswers().mockResolvedValue(answeredAsk);
    const page = await drawKeyedThreads(1_440, {
      asks: [{ ...row, thread: { ...row.thread, ask: open } }],
      comments: [],
      main: PageMain,
      search: "&state=open",
    });
    try {
      await waitFor(() => expect(page.opened()).toEqual(openThread("ask-1")));
      const option = await screen.findByRole("radio", { name: pick });
      act(() => option.focus());
      await page.user.keyboard(" ");
      act(() => screen.getByRole("button", { name: "Answer" }).focus());
      await page.user.keyboard("{Enter}");
      await waitFor(() => expect(listed).toHaveBeenCalled());
      await afterFrameAndTasks();
      expect(inPane(), "once the answer landed").toBe(when === "later");

      await act(async () => readList());
      await waitFor(() =>
        expect(document.querySelector("[data-issue-threads-empty]")).not.toBeNull()
      );
      await afterFrameAndTasks();
      expect(screen.queryByTestId("inbox-pane-scroller")).toBeNull();
      const stays = '[data-issue-threads-scroller], section[aria-label="Issue threads"]';
      expect(document.activeElement?.matches(stays), "the focus left the list and its tab").toBe(
        true
      );
    } finally {
      page.restore();
    }
  }
);

function inPane(): boolean {
  return document.activeElement?.closest('[data-testid="inbox-pane-scroller"]') != null;
}
