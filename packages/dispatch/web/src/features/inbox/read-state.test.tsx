import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import type {
  Agent,
  Comment,
  IssueDetails,
  Message,
  MessageRead,
  MyRepliesResponse,
  MyReplyRow,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock, realClock, tick } from "../../__tests__/fake-clock";
import { pressHeld } from "../../__tests__/held-press";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { statesOf } from "../../__tests__/registry-states";
import {
  answerAgentStates,
  answerInboxDismisses,
  answerThreadReads,
} from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { api, NetworkError } from "../../api/client";
import {
  agentMessagesQuery,
  askThreadQuery,
  inboxQuery,
  inboxThreadsQuery,
  myInboxCountQuery,
  myRepliesOwnerQuery,
  userAgentStateQuery,
  whoAmIQuery,
} from "../../api/queries";
import { compareTimestamps } from "../../lib/timestamps";
import { credentialPage } from "../credentials/pending-fixture";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { commentQuery, messageQuery } from "../refs/reference-target";
import { KeymapProvider } from "../shell/KeymapProvider";
import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { answeredAsk, thread as askRead, openAsk } from "./ask-card-fixture";
import { Inbox } from "./Inbox";
import { mockCommentThreadReads } from "./inbox-fixture";
import { widenToReadingPane } from "./inbox-page-fixture";
import { ThreadRowCard } from "./ThreadRowCard";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const AS_OF = "2026-10-12T02:00:00Z";
const NEWEST = "2026-10-12T01:00:00Z";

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

function threadsRead(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return { as_of: AS_OF, limit: 0, offset: 0, rows: [...rows], total: rows.length };
}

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
  client.setQueryData(myInboxCountQuery().queryKey, {
    asks_waiting: 0,
    by_type: {},
    needs_you: rows.length,
    threads_unread: rows.length,
  });
  client.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, threadsRead(rows));
  return client;
}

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

function newestTurn(id: string): Element {
  const turn = document.querySelector(`[data-inbox-thread-turn="${id}"]`);
  const watched = turn?.parentElement;
  if (watched === null || watched === undefined) throw new Error(`${id} is not drawn`);
  return watched;
}

function mockCommentReads(): void {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getCredentialPending", credentialPage([]));
  spy("getCredentialWaitingCount", 0);
  restores.push(
    mockCommentThreadReads([
      {
        comment: comment("comment-1", "The retry budget is too small."),
        replies: [
          comment("comment-2", "Agreed.", {
            author: { id: "bob", kind: "user" },
            created_at: NEWEST,
            reply_to: "comment-1",
          }),
        ],
      },
      { comment: comment("comment-9", "And the timeout."), replies: [] },
    ])
  );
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
    await screen.findByTestId("inbox-pane");
    const line = await waitFor(() => {
      expect(document.querySelector('[data-inbox-pane-body="issue"]')).not.toBeNull();
      const drawn = document.querySelector<HTMLElement>(
        '[data-foot-conversation="line"] [data-foot-line]'
      );
      if (drawn === null) throw new Error("the thread draws no closed conversation line");
      return drawn;
    });
    await user.click(line);
    await waitFor(() =>
      expect(document.querySelector('[data-inbox-thread-turn="comment-2"]')).not.toBeNull()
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
    cleanup();
    narrow();
  }
});

test.each([
  {
    pane: true,
    title:
      "in the reading column's head, a keyboard Dismiss gives the focus to a control that stays",
  },
  {
    pane: false,
    title:
      "on the drawer's thread card, a keyboard Dismiss gives the focus to a control that stays",
  },
])("$title", async ({ pane }) => {
  const user = userEvent.setup();
  const rows = [commentRow("comment-1", "The retry budget"), commentRow("comment-9", "Timeouts")];
  const client = seeded(rows);
  mockCommentReads();
  spy("listMyReplies", threadsRead(rows.slice(1)));
  const answer = Promise.withResolvers<{ dismissed: number }>();
  const dismissed = answerInboxDismisses().mockReturnValue(answer.promise);
  const narrow = pane ? widenToReadingPane() : undefined;
  renderInbox(client, { pane });
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const surface = await screen.findByTestId(pane ? "inbox-pane" : "inbox-list");
    const control = await within(surface).findByRole("button", {
      name: "Dismiss: The retry budget",
    });
    if (!pane) expect(control.closest("[data-inbox-thread-card]")).not.toBeNull();
    const list = screen.getByTestId("inbox-list");
    const next = list.querySelector('[data-inbox-row="reply:comment-9"]');
    expect(next).toHaveTextContent("Timeouts");
    act(() => control.focus());
    await user.keyboard("{Enter}");

    await waitFor(() =>
      expect(list.querySelector('[data-inbox-row="reply:comment-1"]')).toBeNull()
    );
    expect(dismissed).toHaveBeenCalledTimes(1);
    expect(next).toHaveFocus();
  } finally {
    stopFocusFixup();
    await act(async () => answer.resolve({ dismissed: 1 }));
    cleanup();
    narrow?.();
    client.clear();
  }
});

test("Mark read keeps the focus while the mark is sent", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<void>();
  const mark = answerThreadReads().mockReturnValue(answer.promise);
  mockCommentReads();
  const client = seeded([]);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ThreadRowCard thread={commentRow("comment-1", "The retry budget")} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByTestId("inbox-thread-comment");
    const button = screen.getByRole("button", { name: "Mark read" });
    await pressHeld(user, button, { name: "Mark read", sent: () => mark.mock.calls.length });
    expect(button).toHaveTextContent("Marking read…");
  } finally {
    await act(async () => answer.resolve());
    view.unmount();
  }
});

test("a Mark read the reader stopped says what Retry does, not a message's words", async () => {
  answerThreadReads().mockRejectedValue(
    new NetworkError("/api/v1/me/threads/comment-1/read", new TypeError("Failed to fetch"))
  );
  mockCommentReads();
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

    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("this thread's read mark", "saved", {
        method: "PUT",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
  }
});

test("a Mark read's Retry marks what the stopped press marked, not the row's newer reply", async () => {
  const mark = answerThreadReads().mockRejectedValue(
    new NetworkError("/api/v1/me/threads/comment-1/read", new TypeError("Failed to fetch"))
  );
  mockCommentReads();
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
    const stoppedKey = mark.mock.calls[0]?.[2]?.key;
    const stopped = mark.mock.calls.length;

    view.rerender(
      card({
        ...row,
        reply: { ...row.reply, created_at: "2026-10-12T01:30:00Z", id: "comment-1-later" },
      })
    );
    mark.mockResolvedValue(undefined);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(1_000);

    expect(mark).toHaveBeenCalledTimes(stopped + 1);
    const again = mark.mock.calls.at(-1);
    expect(again?.[1]).toEqual({ read_through: NEWEST });
    expect(again?.[2]?.key).toBe(stoppedKey);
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
  const state = answerAgentStates().mockResolvedValue({ unread_replies: 0 });
  const threadMark = answerThreadReads().mockResolvedValue(undefined);
  restores.push(
    spyOn(api, "listAgents").mockResolvedValue([session]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf([session]))
  );
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [
        message("reply-1", "Looked at it.", {
          author: { id: "planner", kind: "session" },
          created_at: NEWEST,
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  const client = seeded([]);
  client.setQueryData(userAgentStateQuery().queryKey, {
    planner: { unread_replies: 1 },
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

    expect(state.mock.calls).toEqual([["planner", { read_replies: ["reply-1"] }, keyedAttempt]]);
    expect(threadMark).not.toHaveBeenCalled();
  } finally {
    viewport.restore();
  }
});

const READ_BEFORE = "2026-10-12T00:30:00Z";

const LATER = "2026-10-12T01:30:00Z";

const LATER_WORDS = "Wait, one more thing.";

function bobs<T extends Comment | Message>(
  write: (id: string, body: string, overrides: Partial<T>) => T,
  replyTo: Partial<T>
): readonly [T, T] {
  const reply = (id: string, body: string, at: string) =>
    write(id, body, { author: { id: "bob", kind: "user" }, created_at: at, ...replyTo });
  return [reply("reply-2", "Agreed.", NEWEST), reply("reply-3", LATER_WORDS, LATER)];
}

const REPLY_WORDS: Readonly<Record<string, string>> = {
  "reply-2": "Agreed.",
  "reply-3": LATER_WORDS,
};

async function footLine(pane: HTMLElement): Promise<HTMLElement> {
  return await waitFor(() => {
    const line = pane.querySelector<HTMLElement>("[data-foot-line]");
    if (line === null) throw new Error("the conversation's line is not drawn");
    return line;
  });
}

async function openFoot(pane: HTMLElement): Promise<void> {
  const line = await footLine(pane);
  if (line.getAttribute("aria-expanded") !== "true") await act(async () => line.click());
  await waitFor(() => expect(line).toHaveAttribute("aria-expanded", "true"));
}

function askReply(pane: HTMLElement, id: string): Element {
  const words = REPLY_WORDS[id] ?? id;
  const reply = [...pane.querySelectorAll("[data-reply]")].find((one) =>
    one.textContent?.includes(words)
  );
  if (reply === undefined) throw new Error(`${id} is not drawn`);
  return reply;
}

function threadReads(kind: "comment" | "message" | "ask") {
  if (kind === "comment") {
    const [seen, later] = bobs<Comment>(comment, { reply_to: "thread-1" });
    const answer = (shown: readonly Comment[]) => ({
      comment: comment("thread-1", "The retry budget is too small."),
      replies: shown,
    });
    return {
      both: answer([seen, later]),
      first: answer([seen]),
      key: commentQuery("thread-1").queryKey,
      later,
      read: spyOn(api, "getComment"),
      seen,
    };
  }
  if (kind === "message") {
    const [seen, later] = bobs<Message>(message, {
      in_reply_to: "thread-1",
      issue_key: "CORE-1",
      target: null,
    });
    const answer = (shown: readonly Message[]) => ({
      message: message("thread-1", "The retry budget is too small.", {
        issue_key: "CORE-1",
        target: null,
      }),
      replies: shown,
    });
    return {
      both: answer([seen, later]),
      first: answer([seen]),
      key: messageQuery("CORE-1", "thread-1").queryKey,
      later,
      read: spyOn(api, "getMessage"),
      seen,
    };
  }
  const [seen, later] = bobs<Comment>(comment, { ask_id: "thread-1" });
  const answer = (shown: readonly Comment[]) => ({
    ...askRead(answeredAsk({ id: "thread-1" })),
    replies: [...shown],
  });
  return {
    both: answer([seen, later]),
    first: answer([seen]),
    key: askThreadQuery("thread-1").queryKey,
    later,
    read: spyOn(api, "getAsk"),
    seen,
  };
}

test.each(["comment", "message", "ask"] as const)(
  "a %s thread whose read fails marks only the reply on screen once its conversation is open, and the new reply once it dwells",
  async (kind) => {
    const narrow = widenToReadingPane();
    const viewport = installIntersectionObserver();
    spy("getIssue", { closed_at: null } as unknown as IssueDetails);
    spy("getCredentialPending", credentialPage([]));
    spy("getCredentialWaitingCount", 0);
    spy("getIssueSubscribers", { rows: [] });
    const reads = threadReads(kind);
    restores.push(reads.read);
    reads.read.mockResolvedValue(reads.first as never);
    const row = (reply: Comment | Message, count: number): MyReplyRow =>
      replyRow("thread-1", {
        issue: { key: "CORE-1", title: "Fix the thing" },
        kind,
        read_through: READ_BEFORE,
        ref:
          kind === "comment"
            ? "/issues/CORE-1/comments/thread-1"
            : `/issues/CORE-1?${kind}=thread-1`,
        reply: {
          author: reply.author,
          created_at: reply.created_at,
          first_line: reply.body,
          id: reply.id,
          kind: "reply",
        },
        subject: kind === "ask" ? "Which release path?" : "The retry budget",
        unread_count: count,
      });
    const newer = row(reads.later, 2);
    let readThrough = READ_BEFORE;
    const mark = answerThreadReads().mockImplementation(async (_id, body) => {
      if (compareTimestamps(body.read_through, readThrough) > 0) readThrough = body.read_through;
    });
    const unreadSet = spyOn(api, "listMyReplies").mockImplementation(async () =>
      threadsRead(compareTimestamps(readThrough, LATER) < 0 ? [newer] : [])
    );
    restores.push(unreadSet);
    const client = seeded([row(reads.seen, 1)]);
    renderInbox(client);
    const marks = () => mark.mock.calls.map((call) => call.slice(0, 2));
    try {
      const pane = await screen.findByTestId("inbox-pane");
      const watched = (id: string) => (kind === "ask" ? askReply(pane, id) : newestTurn(id));
      await waitFor(() => expect(pane).toHaveTextContent("Agreed."));
      await openFoot(pane);
      reads.read.mockRejectedValue(new Error("503 from the thread read"));
      await act(async () => {
        client.setQueryData(inboxThreadsQuery().queryKey, threadsRead([newer]));
        client.setQueryData(
          myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey,
          threadsRead([newer])
        );
        await client.refetchQueries({ queryKey: reads.key });
      });
      expect(pane).not.toHaveTextContent(LATER_WORDS);

      await onFakeClock(() => dwellOn(viewport, watched("reply-2")));
      expect(marks()).toEqual([["thread-1", { read_through: NEWEST }]]);
      await waitFor(() => expect(unreadSet).toHaveBeenCalled());
      expect(
        client.getQueryData<MyRepliesResponse>(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey)
          ?.rows
      ).toEqual([newer]);

      reads.read.mockResolvedValue(reads.both as never);
      await act(async () => {
        await client.refetchQueries({ queryKey: reads.key });
      });
      await waitFor(() => expect(pane).toHaveTextContent(LATER_WORDS));
      expect(marks()).toHaveLength(1);
      await onFakeClock(() => dwellOn(viewport, watched("reply-3")));
      expect(marks()).toEqual([
        ["thread-1", { read_through: NEWEST }],
        ["thread-1", { read_through: LATER }],
      ]);
    } finally {
      viewport.restore();
      cleanup();
      narrow();
    }
  }
);

test("a question's thread is not read while its newest reply is below the fold once its conversation is open, and is read once that reply dwells", async () => {
  const narrow = widenToReadingPane();
  const viewport = installIntersectionObserver();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getCredentialPending", credentialPage([]));
  spy("getCredentialWaitingCount", 0);
  spy("getIssueSubscribers", { rows: [] });
  const reads = threadReads("ask");
  restores.push(reads.read);
  reads.read.mockResolvedValue(reads.both as never);
  const mark = answerThreadReads().mockResolvedValue(undefined);
  const row = replyRow("thread-1", {
    issue: { key: "CORE-1", title: "Fix the thing" },
    kind: "ask",
    read_through: READ_BEFORE,
    ref: "/issues/CORE-1?ask=thread-1",
    reply: {
      author: reads.later.author,
      created_at: reads.later.created_at,
      first_line: reads.later.body,
      id: reads.later.id,
      kind: "reply",
    },
    subject: "Which release path?",
    unread_count: 2,
  });
  renderInbox(seeded([row]));
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(pane).toHaveTextContent(LATER_WORDS));
    await openFoot(pane);
    const card = pane.querySelector('[data-inbox-thread="thread-1"]') as Element;
    const newest = [...pane.querySelectorAll("[data-reply]")].find((reply) =>
      reply.textContent?.includes(LATER_WORDS)
    ) as Element;
    act(() => viewport.hide(newest));

    await onFakeClock(() => dwellOn(viewport, card, { height: 2400, screen: 800, visible: 800 }));
    expect(mark).not.toHaveBeenCalled();

    await onFakeClock(() => dwellOn(viewport, newest));
    expect(mark.mock.calls).toEqual([["thread-1", { read_through: LATER }, keyedAttempt]]);
  } finally {
    viewport.restore();
    cleanup();
    narrow();
  }
});

test("a question's thread with neither a reply nor an answer is read once the question dwells", async () => {
  const narrow = widenToReadingPane();
  const viewport = installIntersectionObserver();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getCredentialPending", credentialPage([]));
  spy("getCredentialWaitingCount", 0);
  spy("getIssueSubscribers", { rows: [] });
  const read = spyOn(api, "getAsk").mockResolvedValue({
    ...askRead(openAsk({ created_at: LATER, id: "thread-1", issue_key: "CORE-1" })),
    replies: [],
  } as never);
  restores.push(read);
  const mark = answerThreadReads().mockResolvedValue(undefined);
  const row = replyRow("thread-1", {
    issue: { key: "CORE-1", title: "Fix the thing" },
    kind: "ask",
    read_through: READ_BEFORE,
    ref: "/issues/CORE-1?ask=thread-1",
    subject: "Which release path?",
    unread_count: 1,
  });
  renderInbox(seeded([row]));
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const card = await waitFor(() => {
      const found = pane.querySelector('[data-inbox-thread="thread-1"]');
      expect(found).not.toBeNull();
      return found as Element;
    });
    expect(mark).not.toHaveBeenCalled();

    await onFakeClock(() => dwellOn(viewport, card));
    expect(mark.mock.calls).toEqual([["thread-1", { read_through: LATER }, keyedAttempt]]);
  } finally {
    viewport.restore();
    cleanup();
    narrow();
  }
});

test("an Agent thread marks the unread replies on screen at the dwell, and a later one after its own dwell", async () => {
  const viewport = installIntersectionObserver();
  const state = answerAgentStates().mockResolvedValue({ unread_replies: 1 });
  restores.push(
    spyOn(api, "listAgents").mockResolvedValue([session]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf([session]))
  );
  const planner = { id: "planner", kind: "session" } as const;
  const first = message("reply-1", "Looked at it.", {
    author: planner,
    created_at: NEWEST,
    in_reply_to: "message-1",
  });
  const later = message("reply-2", LATER_WORDS, {
    author: planner,
    created_at: LATER,
    in_reply_to: "message-1",
  });
  const exchange = (replies: Message[]): MessageRead[] => [
    { message: message("message-1", "Have a look at the build"), replies },
  ];
  const conversation = spyOn(api, "listAgentMessages").mockResolvedValue(exchange([first]));
  restores.push(conversation);
  const client = seeded([]);
  client.setQueryData(userAgentStateQuery().queryKey, { planner: { unread_replies: 1 } });
  const card = (thread: MyReplyRow) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ThreadRowCard thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(card(plannerAgentRow()));
  const drawn = (id: string) => document.querySelector(`[data-inbox-thread-turn="${id}"]`);
  try {
    await waitFor(() => expect(drawn("reply-1")).not.toBeNull());
    conversation.mockRejectedValue(new Error("503 from the conversation read"));
    view.rerender(
      card(plannerAgentRow({ unread_count: 2, unread_reply_ids: ["reply-1", "reply-2"] }))
    );
    await act(async () => {
      await client.refetchQueries({ queryKey: agentMessagesQuery("planner").queryKey });
    });
    expect(drawn("reply-2")).toBeNull();

    await onFakeClock(() => dwellOn(viewport, newestTurn("reply-1")));
    expect(state.mock.calls).toEqual([["planner", { read_replies: ["reply-1"] }, keyedAttempt]]);

    conversation.mockResolvedValue(exchange([first, later]));
    await act(async () => {
      await client.refetchQueries({ queryKey: agentMessagesQuery("planner").queryKey });
    });
    await waitFor(() => expect(drawn("reply-2")).not.toBeNull());
    await act(async () => {});
    expect(state).toHaveBeenCalledTimes(1);
    await onFakeClock(() => dwellOn(viewport, newestTurn("reply-2")));
    expect(state.mock.calls).toEqual([
      ["planner", { read_replies: ["reply-1"] }, keyedAttempt],
      ["planner", { read_replies: ["reply-1", "reply-2"] }, keyedAttempt],
    ]);
  } finally {
    viewport.restore();
  }
});
