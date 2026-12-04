/**
 * What reading a thread in the Inbox does: the mark it writes, and the row it leaves exactly where
 * it was, drawn as read (INFRA-450). Only a dismiss takes a row out of the list.
 */

import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { whoami } from "../../__tests__/fake-answers/auth";
import { issue } from "../../__tests__/fake-answers/issues";
import { onFakeClock, onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { failTransport, received, serve } from "../../__tests__/fake-server";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { emptyPage } from "../../__tests__/network";
import { answerAgentStates, answerThreadReads } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { api } from "../../api/client";
import {
  inboxQuery,
  inboxThreadsQuery,
  myRepliesCountQuery,
  myRepliesOwnerQuery,
  userAgentStateQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { Agent, Comment, IssueDetails, Message, MyReplyRow } from "../../api/types";
import type { WholeList } from "../../api/whole-list";
import { markOf } from "../agents/marks-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { Inbox } from "./Inbox";
import { ThreadRowCard } from "./ThreadRowCard";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const AS_OF = "2026-10-12T02:00:00Z";
const NEWEST = "2026-10-12T01:00:00Z";

/** Every API mock a test installed, restored after it. */
const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
  window.localStorage.clear();
});

function spy<K extends keyof typeof api>(name: K, value: unknown): void {
  restores.push(spyOn(api, name).mockResolvedValue(value as never));
}

function commentRow(threadId: string, subject: string): MyReplyRow {
  return replyRow(threadId, {
    issue: { key: "CORE-1", title: "Fix the thing" },
    read_through: "2026-10-12T00:30:00Z",
    reply: {
      author: { id: "bob", kind: "user" },
      created_at: NEWEST,
      first_line: "Agreed.",
      id: `${threadId}-reply`,
      kind: "reply",
    },
    subject,
  });
}

function comment(id: string, body: string, overrides: Partial<Comment> = {}): Comment {
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    ask_id: null,
    author: { id: "alice", kind: "user" },
    body,
    created_at: "2026-10-12T00:00:00Z",
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    edited_at: null,
    id,
    issue_key: "CORE-1",
    mentions: [],
    reply_block: null,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...overrides,
  };
}

function threadsRead(rows: readonly MyReplyRow[]): WholeList<"/api/v2/me/threads"> {
  return { as_of: AS_OF, items: [...rows], limit: 0, offset: 0, total: rows.length };
}

/** A client holding everything the Inbox reads but the thread's own comments. */
function seeded(rows: readonly MyReplyRow[]): QueryClient {
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(inboxQuery().queryKey, []);
  client.setQueryData(inboxThreadsQuery().queryKey, threadsRead(rows));
  client.setQueryData(myRepliesCountQuery().queryKey, rows.length);
  // The unread set `useMarkThreadRead` watches: without the thread in it nothing is marked.
  client.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, threadsRead(rows));
  return client;
}

/** `pane: false` is the drawer's list of cards, where a thread is read in its own row: the page
 *  reads one row at a time at every width. */
function renderInbox(client: QueryClient, { pane = true }: { pane?: boolean } = {}): void {
  render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <Inbox pane={pane} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** The element the read mark watches: the wrapper around the thread's newest message. */
function newestTurn(id: string): Element {
  const turn = document.querySelector(`[data-inbox-thread-turn="${id}"]`);
  const watched = turn?.parentElement;
  if (watched === null || watched === undefined) throw new Error(`${id} is not drawn`);
  return watched;
}

/** The width the Inbox shows its reading column from (1280 px); happy-dom answers `matchMedia`
 *  from the window it is given. */
function widenToReadingPane(): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 1440 });
  return () => window_.happyDOM.setViewport({ width: was });
}

function mockCommentReads(): void {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getCredentialPending", []);
  spy("listComments", [
    comment("comment-1", "The retry budget is too small."),
    comment("comment-2", "Agreed.", {
      author: { id: "bob", kind: "user" },
      created_at: NEWEST,
      reply_to: "comment-1",
    }),
    comment("comment-9", "And the timeout."),
  ]);
}

test("a card read by the dwell rule stays in the list, drawn as read", async () => {
  const viewport = installIntersectionObserver();
  const mark = answerThreadReads().mockResolvedValue(undefined);
  mockCommentReads();
  const row = commentRow("comment-1", "The retry budget");
  const client = seeded([row]);
  renderInbox(client, { pane: false });
  try {
    await screen.findByTestId("inbox-thread-comment");
    await waitFor(() => expect(document.querySelector('[aria-label="Unread"]')).not.toBeNull());

    await onFakeClock(() => dwellOn(viewport, newestTurn("comment-2")));
    expect(mark.mock.calls).toEqual([["comment-1", { read_through: NEWEST }, keyedAttempt]]);

    // The next read of the Inbox still holds the row - a thread stays until it is dismissed - and
    // says it is read now.
    act(() => {
      client.setQueryData(
        inboxThreadsQuery().queryKey,
        threadsRead([{ ...row, unread: false, unread_count: 0 }])
      );
    });
    expect(document.querySelector("[data-inbox-thread-card]")).not.toBeNull();
    expect(document.querySelector('[aria-label="Unread"]')).toBeNull();
    expect(screen.queryByLabelText("Inbox empty state")).not.toBeInTheDocument();
  } finally {
    viewport.restore();
  }
});

test("a row read in the column stays in the list after the selection moves off it", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const viewport = installIntersectionObserver();
  const mark = answerThreadReads().mockResolvedValue(undefined);
  mockCommentReads();
  const rows = [commentRow("comment-1", "The retry budget"), commentRow("comment-9", "Timeouts")];
  const client = seeded(rows);
  renderInbox(client);
  try {
    // The Inbox selects the first row for the reader, and the column draws its thread.
    await screen.findByTestId("inbox-pane");
    await waitFor(() =>
      expect(document.querySelector('[data-inbox-pane-body="issue"]')).not.toBeNull()
    );

    await onFakeClock(() => dwellOn(viewport, newestTurn("comment-2")));
    expect(mark.mock.calls).toEqual([["comment-1", { read_through: NEWEST }, keyedAttempt]]);

    act(() => {
      client.setQueryData(
        inboxThreadsQuery().queryKey,
        threadsRead([
          { ...(rows[0] as MyReplyRow), unread: false, unread_count: 0 },
          rows[1] as MyReplyRow,
        ])
      );
    });
    const read = document.querySelector('[data-inbox-row="reply:comment-1"]');
    expect(read).not.toBeNull();
    expect(read?.querySelector('[aria-label="Unread"]')).toBeNull();

    // The selection moves off it: the row the reader has read is still listed, drawn as read.
    const other = document.querySelector<HTMLElement>('[data-inbox-row="reply:comment-9"]');
    await user.click(other as HTMLElement);
    await waitFor(() =>
      expect(
        document.querySelector('[data-inbox-row="reply:comment-9"][data-inbox-selected]')
      ).not.toBeNull()
    );
    expect(document.querySelector('[data-inbox-row="reply:comment-1"]')).not.toBeNull();
  } finally {
    viewport.restore();
    narrow();
  }
});

// A card's Mark read is a `PUT` of the thread's mark. One the reader stopped may have been saved,
// so the card neither says it failed nor shows the stopped write's own words, which are a
// composer's and speak of a message: it says what its Retry does with the mark.
function serveCommentReads(): void {
  const items = [
    comment("comment-1", "The retry budget is too small."),
    comment("comment-2", "Agreed.", {
      author: { id: "bob", kind: "user" },
      created_at: NEWEST,
      reply_to: "comment-1",
    }),
    comment("comment-9", "And the timeout."),
  ];
  serve("get", "/auth/whoami", whoami({ login: "alice" }));
  serve("get", "/api/v2/issues/{key}", issue({ closed_at: null }));
  serve("get", "/api/v2/issues/{key}/comments", { ...emptyPage, items, total: items.length });
  serve("get", "/api/v2/issues/{key}/subscribers", emptyPage);
}

test("a Mark read the reader stopped says what Retry does, not a message's words", async () => {
  failTransport("patch", "/api/v2/me/marks/{kind}/{id}", "failed fetch");
  serveCommentReads();
  // No thread is unread to the card's watcher, so the press is the one write the card makes.
  const client = seeded([]);
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ThreadRowCard thread={commentRow("comment-1", "The retry budget")} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  await screen.findByTestId("inbox-thread-comment");
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    await user.click(screen.getByRole("button", { name: "Mark read" }));
    await stopTheLateWrite(client);

    // The alert's paragraph, without its Retry button's name.
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      "Dispatch has not confirmed this thread's read mark: it may have been saved. Retry asks again under the same key, so it is saved at most once if you retry within 24 hours of the first try. After that Dispatch no longer knows the key: a Retry is a new write and may be saved twice."
    );
  } finally {
    realClock();
  }
});

// The row moves on while a stopped mark's refusal is on screen: a newer reply arrives and the
// list read again names it. The card's Retry is still the stopped mark, so it marks the thread
// through the reply that mark was of, not through the newer one the card draws by then.
test("a Mark read's Retry marks what the stopped press marked, not the row's newer reply", async () => {
  failTransport("patch", "/api/v2/me/marks/{kind}/{id}", "failed fetch");
  serveCommentReads();
  const client = seeded([]);
  const row = commentRow("comment-1", "The retry budget");
  const card = (thread: MyReplyRow) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ThreadRowCard thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(card(row));
  await screen.findByTestId("inbox-thread-comment");
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    await user.click(screen.getByRole("button", { name: "Mark read" }));
    await stopTheLateWrite(client);
    const before = received({ method: "patch", route: "/api/v2/me/marks/{kind}/{id}" });
    const stoppedKey = before[0]?.idempotencyKey;
    expect(stoppedKey).toEqual(expect.any(String));
    const stopped = before.length;

    view.rerender(
      card({
        ...row,
        reply: { ...row.reply, created_at: "2026-10-12T01:30:00Z", id: "comment-1-later" },
      })
    );
    serve("patch", "/api/v2/me/marks/{kind}/{id}", ({ body, params }) =>
      markOf(
        "thread",
        params.id,
        "read_through" in body && typeof body.read_through === "string"
          ? { read_through: body.read_through }
          : {}
      )
    );
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(1_000);
    await onRealTurns(
      () =>
        received({ method: "patch", route: "/api/v2/me/marks/{kind}/{id}" }).length ===
          stopped + 1 && screen.queryByRole("alert") === null,
      "retried read mark settled"
    );

    expect(screen.queryByRole("alert")).toBeNull();
    const after = received({ method: "patch", route: "/api/v2/me/marks/{kind}/{id}" });
    expect(after).toHaveLength(stopped + 1);
    expect(after.at(-1)).toEqual(
      expect.objectContaining({
        body: { read_through: NEWEST },
        idempotencyKey: stoppedKey,
        params: { id: "comment-1", kind: "thread" },
      })
    );
  } finally {
    realClock();
  }
});

const session: Agent = {
  capabilities: ["steer", "btw"],
  dir: "/work",
  host: "box",
  last_activity: "2026-10-12T00:00:00Z",
  last_seen: Date.now(),
  machine_id: "box",
  open_asks: 0,
  roles: [],
  session_id: "planner",
  state: "live",
  title: "Planner",
};

function message(id: string, body: string, overrides: Partial<Message> = {}): Message {
  return {
    author: { id: "alice", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-10-12T00:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: "session:planner",
    ...overrides,
  };
}

test("an Agent thread is read by reply id, and moves no session read mark", async () => {
  const viewport = installIntersectionObserver();
  const state = answerAgentStates().mockResolvedValue({
    id: "planner",
    kind: "agent",
    unread_replies: 0,
  });
  const threadMark = answerThreadReads().mockResolvedValue(undefined);
  spy("listAgents", [session]);
  spy("listAgentMessages", [
    {
      ...message("message-1", "Have a look at the build"),
      replies: [
        message("reply-1", "Looked at it.", {
          author: { id: "planner", kind: "session" },
          created_at: NEWEST,
          in_reply_to: "message-1",
        }),
      ],
      unread: true,
    },
  ]);
  const client = seeded([]);
  // The server still counts a reply of this session's unread, so the mark is wanted.
  client.setQueryData(userAgentStateQuery().queryKey, {
    planner: { id: "planner", kind: "agent", unread_replies: 1 },
  });
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ThreadRowCard thread={plannerAgentRow()} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByTestId("inbox-thread-agent");
    await waitFor(() =>
      expect(document.querySelector('[data-inbox-thread-turn="reply-1"]')).not.toBeNull()
    );

    await onFakeClock(() => dwellOn(viewport, newestTurn("reply-1")));

    // By id, and by id alone: no `read_through` for the session, and no thread mark either.
    expect(state.mock.calls).toEqual([["planner", { read_replies: ["reply-1"] }, keyedAttempt]]);
    expect(threadMark).not.toHaveBeenCalled();
  } finally {
    viewport.restore();
  }
});
