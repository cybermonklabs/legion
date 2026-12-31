import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { jump, onFakeClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, holdFrames, nextFrame } from "../../__tests__/frames";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { expectKept, noAnswer, refusal } from "../../__tests__/kept-page";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { statesOf } from "../../__tests__/registry-states";
import { answerAskAnswers, answerIssueComments } from "../../__tests__/send-answers";
import { test } from "../../__tests__/unmounting-test";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { agentMessagesQuery, inboxQuery, inboxThreadsQuery, issueQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  Agent,
  Artifact,
  Ask,
  Comment,
  IssueDetails,
  Message,
  MessageRead,
  MyReplyRow,
  MyReplyThreadRow,
  ReferenceQuestions,
} from "../../api/types";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { thePageLeftItThere } from "../doc/readers-place";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { specArtifact } from "../margin/margin-fixture";
import { MarkdownBody } from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  MarginReadTogether,
  OPENING_PAUSE_MS,
  PageReadTogether,
  usePageReadsPending,
} from "../refs/reference-reads-together";
import { commentQuery, useReferenceQuery } from "../refs/reference-target";
import { WHOLE_TEXT } from "../refs/task-comments";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { OrderPicker } from "../threads/order-picker-fixture";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { agentRow, plannerAgentRow } from "../threads/replies-fixture";
import { SelectedWordsBar } from "../threads/SelectedWordsBar";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { AskCard } from "./AskCard";
import { answeredAsk, thread as askRead, openAsk } from "./ask-card-fixture";
import { threadsAnswer } from "./inbox-fixture";
import { renderInbox, rowIds, shortRow } from "./inbox-page-fixture";
import { ThreadBody } from "./ThreadBody";
import { ThreadRowCard } from "./ThreadRowCard";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0)) {
    mock.mockRestore();
  }
  window.localStorage.clear();
});

function spy<K extends keyof typeof api>(name: K, value: unknown): void {
  restores.push(spyOn(api, name).mockResolvedValue(value as never));
}

function serveCommentThread([comment, ...replies]: [Comment, ...Comment[]]) {
  const read = spyOn(api, "getComment").mockResolvedValue({ comment, replies });
  restores.push(read);
  return read;
}

function listed(agents: Agent[]): void {
  restores.push(
    spyOn(api, "listAgents").mockResolvedValue(agents),
    spyOn(api, "listAgentStates").mockImplementation(statesOf(agents))
  );
}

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

function commentRow(overrides: Partial<MyReplyThreadRow> = {}): MyReplyThreadRow {
  return {
    issue: { key: "CORE-1", title: "Fix the thing" },
    kind: "comment",
    read_through: "2026-10-12T00:30:00Z",
    ref: "/issues/CORE-1?comment=comment-1",
    reply: {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Agreed.",
      id: "comment-2",
      kind: "reply",
    },
    subject: "The retry budget",
    thread_id: "comment-1",
    unread: true,
    unread_count: 1,
    version: 1,
    priority_from: null,
    resolved_priority: null,
    ...overrides,
  };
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

function renderCard(thread: MyReplyRow): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const tree: ReactNode = (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <main>
          <ThreadRowCard thread={thread} />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
  render(tree);
  return client;
}

const COLUMN_TOP = 40;
const COLUMN_HEIGHT = 600;
const UNREAD_BELOW = 500;

function readingColumn(): HTMLElement {
  let scrolled = 0;
  const column = document.createElement("div");
  column.style.overflowY = "auto";
  Object.defineProperty(column, "clientHeight", { configurable: true, get: () => COLUMN_HEIGHT });
  Object.defineProperty(column, "scrollHeight", { configurable: true, get: () => 4_000 });
  Object.defineProperty(column, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = next;
    },
  });
  document.body.append(column);
  return column;
}

// If this test fails because it is brittle, delete it.
test("a thread opened at its first unread message is the page's own move", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "The retry budget is too small."),
    comment("comment-2", "Agreed.", {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  const column = readingColumn();
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this === column) {
      return {
        bottom: COLUMN_TOP + COLUMN_HEIGHT,
        height: COLUMN_HEIGHT,
        top: COLUMN_TOP,
      } as DOMRect;
    }
    const holdsUnread = this.querySelector("[data-inbox-thread-first-unread]") !== null;
    const top = COLUMN_TOP + (holdsUnread ? UNREAD_BELOW : 0) - column.scrollTop;
    return { bottom: top + 100, height: 100, top } as DOMRect;
  });
  restores.push(rect);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueQuery("CORE-1").queryKey, {
    closed_at: null,
  } as unknown as IssueDetails);
  client.setQueryData(
    ["comments", "CORE-1"],
    [
      comment("comment-1", "The retry budget is too small."),
      comment("comment-2", "Agreed.", {
        author: { id: "bob", kind: "user" },
        created_at: "2026-10-12T01:00:00Z",
        reply_to: "comment-1",
      }),
    ]
  );

  try {
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <ThreadBody openAtFirstUnread thread={commentRow()} />
        </QueryClientProvider>
      </MemoryRouter>,
      { container: column }
    );
    await screen.findByTestId("inbox-thread-comment");

    await waitFor(() => expect(column.scrollTop).toBe(UNREAD_BELOW));
    expect(thePageLeftItThere(column)).toBe(true);

    column.scrollTop = 120;
    expect(thePageLeftItThere(column)).toBe(false);
  } finally {
    cleanup();
    column.remove();
  }
});

test("an Agent row's card draws the message, the session's reply and the composer", async () => {
  listed([session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [
        message("reply-1", "Looked at it.", {
          author: { id: "planner", kind: "session" },
          created_at: "2026-10-12T01:00:00Z",
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow());

  const body = await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(body.textContent).toContain("Have a look at the build"));
  expect(body.textContent).toContain("Looked at it.");
  const turns = [...body.querySelectorAll("[data-inbox-thread-turn]")];
  expect(turns.map((turn) => turn.getAttribute("data-inbox-thread-turn"))).toEqual([
    "message-1",
    "reply-1",
  ]);
  expect(turns[0]?.hasAttribute("data-inbox-thread-unread")).toBe(false);
  expect(turns[1]?.hasAttribute("data-inbox-thread-unread")).toBe(true);
  expect(within(turns[1] as HTMLElement).getByText("New")).toBeTruthy();
  await waitFor(() => expect(body.querySelector("[data-inbox-agent-composer]")).not.toBeNull());
});

function readReplyAcceptedAsTurn(
  withdrawnAt?: string,
  answer?: "the attempt's stored reply" | "a session reply to it",
  refused?: string,
  envelopeId: string | null = "envelope-1"
): void {
  listed([session]);
  const answered = message("reply-2", "The build is green.", {
    author: { id: "planner", kind: "session" },
    created_at: "2026-10-12T01:02:00Z",
    in_reply_to: answer === "a session reply to it" ? "reply-1" : "message-1",
  });
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [
        message("reply-1", "Running it now.", {
          created_at: "2026-10-12T01:00:00Z",
          deliveries: [
            {
              ...messageDeliveryFields(),
              accepted_as: "user_turn",
              accepted_at: "2026-10-12T01:00:05Z",
              attempt: 1,
              created_at: "2026-10-12T01:00:01Z",
              delivery: "steer",
              envelope_id: envelopeId,
              error: refused ?? null,
              message_id: "reply-1",
              reply_id: answer === "the attempt's stored reply" ? answered.id : null,
              session_id: "planner",
              state: refused === undefined ? "sent" : "failed",
              ...(withdrawnAt === undefined ? {} : { withdrawn_at: withdrawnAt }),
            },
          ],
          in_reply_to: "message-1",
        }),
        ...(answer === undefined ? [] : [answered]),
      ],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));
}

test("a reply the session took as a user turn says so and links the live view", async () => {
  readReplyAcceptedAsTurn();

  const note = await screen.findByTestId("agent-reply-accepted");
  expect(note.textContent).toBe(
    "Accepted as a turn of the live conversation, not yet confirmed in it."
  );
  const live = screen.getByRole("link", { name: "Live view" });
  expect(live.getAttribute("href")).toBe("/agents/planner/live");
});

test.each(["the attempt's stored reply", "a session reply to it"] as const)(
  "a reply the session took as a user turn and answered with %s says it was accepted, not that it is unconfirmed, and links the live view",
  async (answer) => {
    readReplyAcceptedAsTurn(undefined, answer);

    const note = await screen.findByTestId("agent-reply-accepted");
    expect(note.textContent).toBe("Accepted as a turn of the live conversation.");
    expect(screen.getByRole("link", { name: "Live view" })).toHaveAttribute(
      "href",
      "/agents/planner/live"
    );
  }
);

test("a reply a stop withdrew says so in place of the taken-as-a-turn line", async () => {
  readReplyAcceptedAsTurn("2026-10-12T01:00:06Z");
  expect(await screen.findByTestId("agent-reply-withdrawn")).toHaveTextContent(
    "A stop withdrew this message before it ran."
  );
  expect(screen.queryByTestId("agent-reply-accepted")).not.toBeInTheDocument();
  expect(screen.getByRole("link", { name: "Live view" })).toHaveAttribute(
    "href",
    "/agents/planner/live"
  );
});

test("a reply the session accepted as a user turn and then answered with an error shows that answer in place of the accept", async () => {
  readReplyAcceptedAsTurn(undefined, undefined, "The session refused the turn");

  expect(await screen.findByTestId("agent-reply-refused")).toHaveTextContent(
    "The session answered: The session refused the turn"
  );
  expect(screen.queryByTestId("agent-reply-accepted")).not.toBeInTheDocument();
  expect(screen.getByRole("link", { name: "Live view" })).toHaveAttribute(
    "href",
    "/agents/planner/live"
  );
});

test("a reply whose accepted attempt failed before Dispatch stored its receipt shows the stored error", async () => {
  readReplyAcceptedAsTurn(undefined, undefined, "The session refused the turn", null);

  expect(await screen.findByTestId("agent-reply-refused")).toHaveTextContent(
    "Accepted as a turn of the live conversation. The attempt failed: The session refused the turn"
  );
  expect(screen.queryByTestId("agent-reply-accepted")).not.toBeInTheDocument();
});

test("a session the live list no longer holds says so and offers no composer", async () => {
  await warmMarkdownRenderer();
  listed([]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [
        message("reply-1", "Looked at it.", {
          author: { id: "planner", kind: "session" },
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow());

  const ended = await screen.findByTestId("agent-session-ended");
  expect(ended.textContent).toBe("Not in the live session list — it may have ended.");
  expect(document.querySelector("[data-inbox-agent-composer]")).toBeNull();
  expect(screen.getByTestId("inbox-thread-agent").textContent).toContain("Looked at it.");
});

test("a listed session that advertises no delivery mode warns above its composer", async () => {
  listed([{ ...session, capabilities: [] }]);
  spy("listAgentMessages", [
    { message: message("message-1", "Have a look"), replies: [] } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));

  await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(screen.getByText("Takes no messages")).toBeTruthy());
  expect(screen.getByTestId("agent-takes-no-messages").textContent).toContain(
    "records a failed attempt"
  );
});

test("a listed session whose capabilities hold no delivery mode warns the same way", async () => {
  listed([{ ...session, capabilities: ["future-capability"] }]);
  spy("listAgentMessages", [
    { message: message("message-1", "Have a look"), replies: [] } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));

  await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(screen.getByText("Takes no messages")).toBeTruthy());
  expect(screen.getByTestId("agent-takes-no-messages").textContent).toBe(
    "This session advertises no delivery mode, so a message sent here records a failed attempt. None of the capabilities it lists is a delivery mode this Dispatch knows."
  );
});

test("a comment thread's card draws the quote it is anchored to and the thread whole", async () => {
  await warmMarkdownRenderer();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "The retry budget is too small."),
    comment("comment-2", "Agreed.", {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  renderCard(
    commentRow({
      anchor: {
        artifact_id: "artifact-1",
        block_id: "b-1",
        mark_id: "mark-1",
        orphaned: false,
        quote: "three attempts",
        version: 2,
      },
    })
  );

  const body = await screen.findByTestId("inbox-thread-comment");
  expect(body.querySelector("[data-inbox-thread-quote]")?.textContent).toBe("three attempts");
  expect(body.textContent).toContain("The retry budget is too small.");
  expect(body.textContent).toContain("Agreed.");
  const turns = [...body.querySelectorAll("[data-inbox-thread-turn]")];
  expect(turns[0]?.hasAttribute("data-inbox-thread-unread")).toBe(false);
  expect(turns[1]?.hasAttribute("data-inbox-thread-unread")).toBe(true);
});

function answerEarlierReads(
  body: (read: string) => Record<string, unknown> | Promise<Record<string, unknown>> | undefined
) {
  const batched = spyOn(api, "getReferenceReads").mockImplementation(async (paths) => ({
    items: await Promise.all(
      paths.map(async (read) => {
        const value = await body(read);
        return { body: value ?? {}, read, status: value === undefined ? 404 : 200 };
      })
    ),
    limit: paths.length,
    offset: 0,
    total: paths.length,
  }));
  restores.push(batched);
  return batched;
}

test("resolving an earlier reply's reference does not remeasure its unchanged table cells", async () => {
  const viewport = installIntersectionObserver();
  restores.push({ mockRestore: viewport.restore });
  const map = Promise.withResolvers<ReferenceQuestions>();
  const questions = answerEarlierReads((read) =>
    read === "/api/v1/asks/ask-2" ? askRead(answeredAsk({ id: "ask-2" })) : map.promise
  );
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "Root"),
    comment("older-reply", "Read #rollout.\n\n| Item | Count |\n| --- | --- |\n| Retry | 3 |", {
      created_at: "2026-10-12T00:10:00Z",
      reply_to: "comment-1",
    }),
    comment("middle-reply", "Already read", {
      created_at: "2026-10-12T00:20:00Z",
      reply_to: "comment-1",
    }),
    comment("comment-2", "Newest", {
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  const rect = spyOn(HTMLTableCellElement.prototype, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 0, 80, 20)
  );
  restores.push(rect);
  const user = userEvent.setup();
  renderCard(commentRow());
  const body = await screen.findByTestId("inbox-thread-comment");
  await user.click(await within(body).findByRole("button", { name: "Show 1 earlier reply" }));
  const table = await within(body).findByRole("table");
  const card = viewport.observed().find((element) => element.contains(table));
  if (card === undefined) throw new Error("the earlier reply is not watched");
  await act(async () => viewport.show(card));
  await waitFor(() => expect(rect.mock.calls.length).toBeGreaterThan(0));
  await waitFor(() =>
    expect(questions).toHaveBeenCalledWith([
      "/api/v1/references/questions?id=older-reply&kind=comment",
    ])
  );
  rect.mockClear();

  await act(async () => {
    map.resolve({
      document: "spec-1",
      questions: [{ ask: "ask-2", block_id: "rollout", reference: "dispatch://CORE-1/ask/ask-2" }],
    });
  });
  await waitFor(() =>
    expect(body.querySelector('[data-dispatch-ref="dispatch://CORE-1/ask/ask-2"]')).not.toBeNull()
  );
  await act(async () => {
    await nextFrame();
    await nextFrame();
  });
  expect(rect.mock.calls).toHaveLength(0);
});

test("an expanded earlier reply waits until it comes into view to read its references", async () => {
  const viewport = installIntersectionObserver();
  restores.push({ mockRestore: viewport.restore });
  const questions = spyOn(api, "getReferenceQuestions").mockRejectedValue(new ApiError(404, {}));
  restores.push(questions);
  const batched = answerEarlierReads(() => undefined);
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "Root"),
    comment("earlier", "Earlier says #rollout.", {
      created_at: "2026-10-12T00:10:00Z",
      reply_to: "comment-1",
    }),
    comment("middle-reply", "Already read", {
      created_at: "2026-10-12T00:20:00Z",
      reply_to: "comment-1",
    }),
    comment("comment-2", "Newest says #rollout.", {
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  const user = userEvent.setup();
  renderCard(commentRow());
  await waitFor(() => expect(questions.mock.calls).toEqual([["comment", "comment-2"]]));
  await user.click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
  const body = await screen.findByText("Earlier says #rollout.");
  expect(questions.mock.calls).toEqual([["comment", "comment-2"]]);
  expect(batched.mock.calls).toHaveLength(0);
  const card = viewport.observed().find((element) => element.contains(body));
  if (card === undefined) throw new Error("the earlier reply is not watched");
  await act(async () => viewport.show(card));
  await waitFor(() =>
    expect(batched).toHaveBeenCalledWith(["/api/v1/references/questions?id=earlier&kind=comment"])
  );
  expect(questions.mock.calls).toEqual([["comment", "comment-2"]]);
});

const snippetURL = "https://github.com/acme/widgets/blob/main/guide.ts#L1-L3";
const pullURL = "https://github.com/acme/widgets/pull/42";

function cachedThread(id: string, firstBody: string) {
  const timing = (at: string) => ({ created_at: `2026-10-12T${at}:00Z`, reply_to: id });
  return {
    comment: comment(id, `Root ${id}`),
    replies: [
      comment(`${id}-earlier`, firstBody, timing("00:10")),
      comment(`${id}-middle`, "Already read", timing("00:20")),
      comment(`${id}-newest`, "Newest", timing("01:00")),
    ],
  };
}

test.each(["before", "after"] as const)(
  "a worded Dispatch link keeps the same focused node and selection made %s viewport entry",
  async (when) => {
    const viewport = installIntersectionObserver();
    restores.push({ mockRestore: viewport.restore });
    spy("getIssue", { closed_at: null });
    const data = cachedThread(
      "comment-1",
      "[A stable written link](dispatch://CORE-1/comment/comment-1)."
    );
    const read = serveCommentThread([data.comment, ...data.replies]);
    renderCard(commentRow());
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
    const link = await screen.findByRole("link", { name: "A stable written link" });
    const card = viewport.observed().find((node) => node.contains(link));
    if (card === undefined) throw new Error("the reply is not watched");
    if (when === "after") await act(async () => viewport.show(card));
    const text = [...link.childNodes].find((node) => node instanceof Text);
    const selection = document.getSelection();
    if (!(text instanceof Text) || selection === null) throw new Error("missing selectable words");
    try {
      link.focus();
      expect(link).toHaveFocus();
      selection.setBaseAndExtent(text, 14, text, 0);
      expect(selection.toString()).toBe("A stable writt");

      if (when === "before") await act(async () => viewport.show(card));

      expect(viewport.observed()).not.toContain(card);
      expect(link.contains(text)).toBe(true);
      expect(selection.toString()).toBe("A stable writt");
      expect(selection.anchorNode === text && selection.focusNode === text).toBe(true);
      expect(selection.anchorOffset).toBe(14);
      expect(selection.focusOffset).toBe(0);
      expect(link).toHaveFocus();
      expect(link.textContent).toBe("A stable written link");
      expect(read).toHaveBeenCalledTimes(1);
    } finally {
      selection.removeAllRanges();
    }
  }
);

for (const kind of ["snippet", "pull request"] as const) {
  test(`an offscreen earlier reply holds its GitHub ${kind} preview`, async () => {
    const viewport = installIntersectionObserver();
    restores.push({ mockRestore: viewport.restore });
    const snippet = spyOn(api, "getGitHubSnippet").mockResolvedValue({
      metadata: { deadline: Date.now() + 60_000, repositoryId: "30" },
      snippet: {
        commit: "0123456789abcdef0123456789abcdef01234567",
        lines: ["const line = 1;"],
        path: "guide.ts",
      },
    });
    const pull = spyOn(api, "githubRest").mockResolvedValue(
      Response.json({ title: "Proposed update" })
    );
    restores.push(snippet, pull);
    spy("getIssue", { closed_at: null });
    const href = kind === "snippet" ? snippetURL : pullURL;
    const data = cachedThread("comment-1", href);
    serveCommentThread([data.comment, ...data.replies]);
    renderCard(commentRow());
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
    const card = await waitFor(() => {
      const watched = viewport
        .observed()
        .find((entry) => entry.getAttribute("data-inbox-reply") === "comment-1-earlier");
      if (watched === undefined || watched.querySelector(".dispatch-markdown a") === null) {
        throw new Error("the watched reply has not painted its link");
      }
      return watched;
    });
    expect(snippet.mock.calls).toHaveLength(0);
    expect(pull.mock.calls).toHaveLength(0);
    await act(async () => viewport.show(card));
    if (kind === "snippet") {
      expect(await screen.findByText("const line = 1;")).toBeTruthy();
      expect(snippet.mock.calls).toHaveLength(1);
      expect(pull.mock.calls).toHaveLength(0);
    } else {
      expect(await screen.findByText("Proposed update")).toBeTruthy();
      expect(pull.mock.calls).toEqual([["/repos/acme/widgets/issues/42"]]);
      expect(snippet.mock.calls).toHaveLength(0);
    }
  });
}

test("a near Inbox reply reads its snippet without replacing a focused link", async () => {
  const viewport = installIntersectionObserver();
  restores.push({ mockRestore: viewport.restore });
  const href = "https://github.com/acme/focus/blob/main/guide.txt#L1";
  const snippet = spyOn(api, "getGitHubSnippet").mockResolvedValue({
    metadata: { deadline: Date.now() + 60_000, repositoryId: "32" },
    snippet: {
      commit: "0123456789abcdef0123456789abcdef01234567",
      lines: ["const afterFocus = true;"],
      path: "guide.txt",
    },
  });
  restores.push(snippet);
  spy("getIssue", { closed_at: null });
  const data = cachedThread("comment-1", `${href}\n\n[Plain link](https://example.test/plain)`);
  serveCommentThread([data.comment, ...data.replies]);
  renderCard(commentRow());
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
  const anchor = await screen.findByRole("link", { name: href });
  const plain = await screen.findByRole("link", { name: "Plain link" });
  const card = viewport.observed().find((el) => el.contains(anchor));
  if (!(card instanceof HTMLElement)) throw new Error("missing held reply");
  anchor.focus();
  expect(anchor).toHaveFocus();
  expect(snippet).not.toHaveBeenCalled();
  await act(async () => viewport.show(card));
  expect(snippet).toHaveBeenCalledTimes(1);
  expect(anchor.isConnected).toBe(true);
  expect(anchor).toHaveFocus();
  const code = await screen.findByText("const afterFocus = true;");
  expect(code.closest("figure")?.querySelector("a")).toBeNull();
  expect(within(card).getAllByRole("link", { name: href })).toEqual([anchor]);
  await user.tab();
  expect(plain).toHaveFocus();
  expect(code.isConnected).toBe(true);
  expect(anchor.isConnected).toBe(true);
});

test("an offscreen earlier reply does not load a Markdown image until near", async () => {
  const viewport = installIntersectionObserver();
  restores.push({ mockRestore: viewport.restore });
  const src = "https://example.test/viewport-image.png";
  spy("getIssue", { closed_at: null });
  const data = cachedThread("comment-1", `![Viewport diagram](${src})`);
  serveCommentThread([data.comment, ...data.replies]);
  renderCard(commentRow());
  await userEvent
    .setup()
    .click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
  const picture = await screen.findByRole("img", { name: "Viewport diagram" });
  const card = viewport.observed().find((element) => element.contains(picture));
  if (card === undefined) throw new Error("the earlier reply is not watched");
  expect(picture).not.toHaveAttribute("src");
  await act(async () => viewport.show(card));
  await waitFor(() =>
    expect(screen.getByRole("img", { name: "Viewport diagram" })).toHaveAttribute("src", src)
  );
});

function PausedPageReads() {
  usePageReadsPending(true);
  return null;
}

function MarginReferenceRead() {
  useReferenceQuery(commentQuery("margin"));
  return null;
}

for (const paused of [false, true]) {
  test(`a near reply reads with the page loader ${paused ? "paused" : "unpaused"}`, async () => {
    const viewport = installIntersectionObserver();
    restores.push({ mockRestore: viewport.restore });
    const batched = answerEarlierReads(() => undefined);
    spy("getIssue", { closed_at: null });
    const data = cachedThread("comment-1", "Earlier says #rollout.");
    const document = "00000000-0000-4000-8000-000000000001";
    serveCommentThread([
      data.comment,
      ...data.replies.map((reply) => ({ ...reply, question_document: document })),
    ]);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const draw = (margin: boolean) => (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <PageReadTogether page="/inbox">
            {paused ? <PausedPageReads /> : null}
            {margin ? (
              <MarginReadTogether gathered>
                <MarginReferenceRead />
              </MarginReadTogether>
            ) : null}
            <ThreadBody thread={commentRow()} />
          </PageReadTogether>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const realTimeout = window.setTimeout.bind(window);
    let held = 0;
    const timer = spyOn(window, "setTimeout").mockImplementation(((
      handler: TimerHandler,
      delay?: number,
      ...args: unknown[]
    ) => {
      if (delay !== OPENING_PAUSE_MS) return realTimeout(handler, delay, ...args);
      held += 1;
      return -held;
    }) as typeof window.setTimeout);
    const view = (() => {
      try {
        return render(draw(false));
      } finally {
        timer.mockRestore();
      }
    })();
    expect(held).toBe(paused ? 1 : 0);
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
    const text = await screen.findByText("Earlier says #rollout.");
    const card = viewport.observed().find((element) => element.contains(text));
    if (card === undefined) throw new Error("the earlier reply is not watched");
    act(() => {
      view.rerender(draw(true));
      viewport.show(card);
    });
    const reply = `/api/v1/references/questions?id=${document}&kind=artifact`;
    await waitFor(() => {
      const paths = batched.mock.calls.map(([reads]) => [...reads].sort());
      expect(paths).toEqual([["/api/v1/comments/margin", reply]]);
    });
  });
}

test("switching between cached threads starts each fold and viewport watch fresh", async () => {
  const viewport = installIntersectionObserver();
  restores.push({ mockRestore: viewport.restore });
  spy("getIssue", { closed_at: null });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const draw = (id: string) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ThreadBody
          thread={commentRow({
            thread_id: id,
            reply: { ...commentRow().reply, id: `${id}-newest` },
          })}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  for (const id of ["comment-a", "comment-b"]) {
    client.setQueryData(["comment", id], cachedThread(id, `Older ${id}`));
  }
  const view = render(draw("comment-a"));
  const user = userEvent.setup();
  const show = () => screen.getByRole("button", { name: "Show 1 earlier reply" });
  const observed = (text: HTMLElement) => viewport.observed().find((card) => card.contains(text));
  await user.click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
  const old = await screen.findByText("Older comment-a");
  const first = observed(old);
  if (first === undefined) throw new Error("the first visit did not watch the earlier reply");
  await act(async () => viewport.show(first));
  expect(observed(old)).toBeUndefined();

  view.rerender(draw("comment-b"));
  expect(await screen.findByText("Root comment-b")).toBeTruthy();
  const bStartsClosed = screen.queryByRole("button", { name: "Show 1 earlier reply" }) !== null;
  const bEarlierMounted = screen.queryByText("Older comment-b") !== null;
  if (bStartsClosed) await user.click(show());
  expect(await screen.findByText("Older comment-b")).toBeTruthy();
  view.rerender(draw("comment-a"));
  expect(await screen.findByText("Root comment-a")).toBeTruthy();
  const aStartsClosed = screen.queryByRole("button", { name: "Show 1 earlier reply" }) !== null;
  if (aStartsClosed) await user.click(show());
  const returned = await screen.findByText("Older comment-a");

  expect({
    aStartsClosed,
    bEarlierMounted,
    bStartsClosed,
    watchesA: observed(returned) !== undefined,
  }).toEqual({ aStartsClosed: true, bEarlierMounted: false, bStartsClosed: true, watchesA: true });
});

test("editing an Inbox reply preserves the punctuation beside an ellipsized reference", async () => {
  const root = comment("comment-1", "Root");
  const reply = comment("named-reply", "Read #rollout. Before.", { reply_to: root.id });
  const ask = answeredAsk({
    id: "named-ask",
    question: "Extraordinarily long question title ".repeat(14),
  });
  spy("getIssue", { closed_at: null });
  spy("getAsk", askRead(ask));
  spy("getReferenceQuestions", {
    document: "spec-1",
    questions: [{ ask: ask.id, block_id: "rollout", reference: `dispatch://CORE-1/ask/${ask.id}` }],
  });
  serveCommentThread([root, reply]);
  const client = renderCard(commentRow());
  const link = () =>
    document.querySelector(
      '[data-inbox-thread-turn="named-reply"] a[data-dispatch-ref*="named-ask"]'
    );
  await waitFor(() => expect(link()?.textContent).toMatch(/…$/));
  const anchor = link();
  expect(anchor?.nextSibling?.textContent).toBe(" Before.");
  const edit = (body: string) =>
    act(async () => {
      client.setQueryData(["comment", root.id], { comment: root, replies: [{ ...reply, body }] });
    });
  await edit("Read #rollout. After.");
  await waitFor(() => expect(link()?.nextSibling?.textContent).toContain("After."));
  const after = link()?.nextSibling?.textContent;
  await edit("Read #rollout! Last.");
  await waitFor(() => expect(link()?.nextSibling?.textContent).toBe("! Last."));
  await act(async () => {
    client.setQueryData(["ask", ask.id], askRead({ ...ask, question: "Short" }));
  });
  await waitFor(() => expect(link()?.textContent).toBe("Short"));
  expect({ after, final: link()?.nextSibling?.textContent, kept: link() === anchor }).toEqual({
    after: " After.",
    final: "! Last.",
    kept: true,
  });
});

test("earlier replies coming into view together ask for their question maps in one request", async () => {
  const viewport = installIntersectionObserver();
  restores.push({ mockRestore: viewport.restore });
  const single = spyOn(api, "getReferenceQuestions").mockRejectedValue(new ApiError(404, {}));
  const batched = answerEarlierReads(() => undefined);
  restores.push(single);
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "Root"),
    comment("earlier-1", "Read #rollout.", {
      created_at: "2026-10-12T00:05:00Z",
      reply_to: "comment-1",
    }),
    comment("earlier-2", "Check #rollout.", {
      created_at: "2026-10-12T00:10:00Z",
      reply_to: "comment-1",
    }),
    comment("middle-reply", "Already read", {
      created_at: "2026-10-12T00:20:00Z",
      reply_to: "comment-1",
    }),
    comment("comment-2", "Newest", {
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  const user = userEvent.setup();
  renderCard(commentRow());
  await user.click(await screen.findByRole("button", { name: "Show 2 earlier replies" }));
  const first = await screen.findByText("Read #rollout.");
  const second = await screen.findByText("Check #rollout.");
  const cards = viewport.observed().filter((card) => card.contains(first) || card.contains(second));
  expect(cards).toHaveLength(2);
  await act(async () => {
    for (const card of cards) viewport.show(card);
  });
  await waitFor(() =>
    expect(single.mock.calls.length + batched.mock.calls.length).toBeGreaterThan(0)
  );
  expect(single.mock.calls).toHaveLength(0);
  expect(batched.mock.calls.map(([paths]) => [...paths].sort())).toEqual([
    [
      "/api/v1/references/questions?id=earlier-1&kind=comment",
      "/api/v1/references/questions?id=earlier-2&kind=comment",
    ],
  ]);
});

function turnHeads(body: HTMLElement): string[] {
  return [...body.querySelectorAll("[data-inbox-thread-turn]")].map(
    (turn) => turn.querySelector("p > span")?.textContent ?? ""
  );
}

test("a comment thread on an issue heads each turn with the author, on, the issue's key and the time", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "The retry budget is too small."),
    comment("comment-2", "Agreed.", {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  renderCard(commentRow());

  const body = await screen.findByTestId("inbox-thread-comment");
  await waitFor(() => expect(turnHeads(body)).toHaveLength(2));
  expect(turnHeads(body)).toEqual([
    expect.stringMatching(/^alice on CORE-1 · \S/),
    expect.stringMatching(/^bob on CORE-1 · \S/),
  ]);
  for (const turn of body.querySelectorAll<HTMLElement>("[data-inbox-thread-turn]")) {
    const key = within(turn).getByRole("link", { name: "CORE-1 Fix the thing" });
    expect([key.textContent, key.getAttribute("href"), key.getAttribute("title")]).toEqual([
      "CORE-1",
      "/issues/CORE-1",
      "Fix the thing",
    ]);
  }
});

test("a comment thread on a project document heads each turn with the document's name", async () => {
  serveCommentThread([
    comment("comment-1", "The replay window is too short.", {
      artifact_id: "artifact-1",
      issue_key: null,
    }),
    comment("comment-2", "Agreed.", {
      artifact_id: "artifact-1",
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      issue_key: null,
      reply_to: "comment-1",
    }),
  ]);
  renderCard(
    commentRow({
      anchor: {
        artifact_id: "artifact-1",
        block_id: "b-1",
        mark_id: "mark-1",
        orphaned: false,
        quote: "replay window",
        version: 1,
      },
      document: { name: "Mirror runbook", project: "CORE", slug: "mirror-runbook" },
      issue: undefined,
      ref: "/projects/CORE/documents/mirror-runbook?comment=comment-1",
    })
  );

  const body = await screen.findByTestId("inbox-thread-comment");
  await waitFor(() => expect(turnHeads(body)).toHaveLength(2));
  expect(turnHeads(body)).toEqual([
    expect.stringMatching(/^alice on Mirror runbook · \S/),
    expect.stringMatching(/^bob on Mirror runbook · \S/),
  ]);
  for (const turn of body.querySelectorAll<HTMLElement>("[data-inbox-thread-turn]")) {
    expect(within(turn).getByRole("link", { name: "Mirror runbook" }).getAttribute("href")).toBe(
      "/projects/CORE/documents/mirror-runbook"
    );
  }
});

test("an Agent thread heads each turn with the author and the time, and names nothing it is on", async () => {
  listed([session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [
        message("reply-1", "Looked at it.", {
          author: { id: "planner", kind: "session" },
          created_at: "2026-10-12T01:00:00Z",
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow());

  const body = await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(turnHeads(body)).toHaveLength(2));
  expect(turnHeads(body)).toEqual([
    expect.stringMatching(/^alice · \S/),
    expect.stringMatching(/^Planner · \S/),
  ]);
});

function askWithReply() {
  const ask = answeredAsk({ issue_key: "CORE-1" });
  const reply = comment("reply-1", "Shipping it tonight.", {
    ask_id: ask.id,
    author: { id: "bob", kind: "user" },
    created_at: "2026-10-12T01:00:00Z",
  });
  return { ask, read: { ...askRead(ask), replies: [reply] } };
}

async function replyHead(container: HTMLElement): Promise<HTMLElement> {
  return await waitFor(() => {
    const head = container.querySelector<HTMLElement>("[data-reply] > p:last-child");
    if (head === null) throw new Error("the thread drew no reply");
    return head;
  });
}

test("an ask's reply in an Inbox thread heads its line with the author, on, the issue's key and the time", async () => {
  const { ask, read } = askWithReply();
  spy("getAsk", read);
  spy("getIssueSubscribers", []);
  renderCard(commentRow({ kind: "ask", ref: `/issues/CORE-1?ask=${ask.id}`, thread_id: ask.id }));

  const head = await replyHead(await screen.findByTestId("inbox-thread-ask"));
  expect(head.textContent).toMatch(/^bob on CORE-1 · \S/);
  const key = within(head).getByRole("link", { name: "CORE-1 Fix the thing" });
  expect([key.textContent, key.getAttribute("href"), key.getAttribute("title")]).toEqual([
    "CORE-1",
    "/issues/CORE-1",
    "Fix the thing",
  ]);
});

test("a reply approval cannot answer or quote a refused secondary document", async () => {
  const user = userEvent.setup();
  const other: Artifact = {
    ...specArtifact,
    id: "artifact-v",
    issue_key: "CORE-2",
    name: "verification.md",
    primary: false,
    ref_key: "CORE-2/verification-md",
    slug: "verification-md",
  };
  const lead = { artifact_id: specArtifact.id, name: "spec.md", requested_version: 4, version: 4 };
  const secondary = {
    address: { issue_key: "CORE-2", slug: other.slug },
    artifact_id: other.id,
    name: other.name,
    requested_version: 2,
    version: 2,
  };
  const question = "Approve spec.md (version 4) and verification.md (version 2)?";
  const draft = "I checked the figures.";
  const ask = openAsk({
    approval: { ...lead, documents: [lead, secondary] },
    approval_artifact: { name: lead.name, primary: true, project: "CORE", slug: "spec" },
    issue_key: "CORE-1",
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question,
  });
  const reply = comment("reply-approval", "The figures are ready.", {
    ask_id: ask.id,
    author: { id: "bob", kind: "user" },
  });
  const row = commentRow({
    kind: "ask",
    ref: `/issues/CORE-1?ask=${ask.id}`,
    reply: { ...commentRow().reply, first_line: reply.body, id: reply.id },
    subject: "Please review",
    thread_id: ask.id,
    unread: false,
    unread_count: 0,
  });
  spy("whoAmI", { event_head: "0", kind: "user", login: "alice" });
  spy("getCredentialPending", { pending: [] });
  spy("getInbox", []);
  spy("getAsk", { ...askRead(ask), replies: [reply] });
  spy("getIssueSubscribers", []);
  restores.push(
    spyOn(api, "listMyReplies").mockImplementation(async (input) =>
      threadsAnswer(input?.state === "inbox" ? [row] : [])
    ),
    spyOn(api, "getArtifact").mockImplementation(async (id) =>
      id === other.id ? other : specArtifact
    )
  );
  const decision = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockReturnValue(decision.promise);
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const readSecondary = (queryFn: () => Promise<Artifact>) =>
    client.fetchQuery({
      queryFn,
      queryKey: ["artifacts", "CORE-2", "verification-md"],
      staleTime: 0,
    });
  await readSecondary(async () => other);
  const { unmount } = renderInbox("/", { beside: <PendingWritesIndicator />, client });
  try {
    await waitFor(() => expect(rowIds()).toContain(`reply:${ask.id}`));
    await user.click(shortRow(`reply:${ask.id}`));
    const card = await screen.findByTestId(`ask-${ask.id}`);
    const inCard = within(card);
    expect(card).toHaveTextContent(question);
    await user.click(inCard.getByRole("radio", { name: "Approve" }));
    const box = inCard.getByRole("textbox");
    await user.click(box);
    await user.paste(draft);
    const answer = inCard.getByRole("button", { name: "Answer" });

    await act(() => readSecondary(() => Promise.reject(noAnswer())).catch(() => undefined));
    expect(card).toHaveTextContent(question);
    expect(box).toHaveValue(draft);
    expect(answer).not.toHaveAttribute("aria-disabled", "true");

    await act(() => readSecondary(() => Promise.reject(refusal())).catch(() => undefined));
    await waitFor(() =>
      expect(card).toHaveTextContent("Approve spec.md (version 4) and a document?")
    );
    await user.click(answer);
    act(() => answer.focus());
    await user.keyboard("{Enter}");
    expect(answerAsk).not.toHaveBeenCalled();
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(answer).toHaveAccessibleDescription(/a document of this request can no longer be read/i);
    expect(answer).toHaveFocus();
    expect(card).not.toHaveTextContent(other.name);
    expect(box).toHaveValue(draft);

    await act(() => readSecondary(async () => other));
    await waitFor(() => expect(card).toHaveTextContent(question));
    await onFakeClock(async () => {
      await userOnFakeClock().click(answer);
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      expect(answerAsk.mock.calls[0]?.slice(0, 2)).toEqual([
        ask.id,
        { expected_edited_at: null, selected: ["Approve"], text: draft },
      ]);
      await jump(SEND_DEADLINE_MS);
      const pending = within(screen.getByTestId("pending-writes"));
      expect(pending.getByText(`Answer to “${question}”`)).toBeInTheDocument();

      await act(() => readSecondary(() => Promise.reject(refusal())).catch(() => undefined));
      await tick(1);
      expect(pending.getByText("Answer")).toBeInTheDocument();
      expect(pending.queryByText(/verification\.md/)).toBeNull();
      expect(box).toHaveValue(draft);

      await act(async () => {
        decision.reject(new ApiError(403, { code: "FORBIDDEN" }));
        await decision.promise.catch(() => undefined);
      });
      await tick(1);
      expect(inCard.getByText("Could not save your answer.")).toBeInTheDocument();
      expect(box).toHaveValue(draft);
    });
  } finally {
    act(() => writesOf(client).clear());
    unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test("the same ask card drawn without what its thread is on names no issue in its reply's head", async () => {
  const { ask, read } = askWithReply();
  spy("getIssueSubscribers", []);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AskCard ask={ask} initialThread={read} thread="inline" variant="full" />
      </QueryClientProvider>
    </MemoryRouter>
  );

  const head = await replyHead(view.container);
  expect(head.textContent).toMatch(/^bob · \S/);
  expect(within(head).queryAllByRole("link", { name: "CORE-1 Fix the thing" })).toHaveLength(0);
});

test("an inbox thread marks an edited message and reads a deleted one as deleted", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const onIssue = { issue_key: "CORE-1", target: null };
  spy("getMessage", {
    message: message("message-1", "Have a look at the build", {
      ...onIssue,
      edited_at: "2026-10-12T00:30:00Z",
    }),
    replies: [
      message("reply-1", "", {
        ...onIssue,
        author: { id: "bob", kind: "user" },
        created_at: "2026-10-12T01:00:00Z",
        deleted_at: "2026-10-12T01:05:00Z",
        deleted_by: { id: "bob", kind: "user" },
        in_reply_to: "message-1",
      }),
    ],
  } satisfies MessageRead);
  renderCard(
    commentRow({ kind: "message", ref: "/issues/CORE-1?message=message-1", thread_id: "message-1" })
  );

  const body = await screen.findByTestId("inbox-thread-message");
  await waitFor(() => expect(body.textContent).toContain("Have a look at the build"));
  const turns = [...body.querySelectorAll("[data-inbox-thread-turn]")];
  expect(turns[0]?.textContent).toContain("edited");
  await waitFor(() => expect(turns[1]?.textContent).toContain("Deleted by"));
});

test("an Inbox thread box, comment or Agent, draws no Cancel reply", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([comment("comment-1", "The retry budget is too small.")]);
  renderCard(commentRow());
  const thread = await screen.findByTestId("inbox-thread-comment");
  await waitFor(() =>
    expect(within(thread).queryAllByRole("form", { name: "Comment composer" }).length).toBe(1)
  );
  expect(within(thread).queryAllByRole("button", { name: "Cancel reply" }).length).toBe(0);
  cleanup();

  listed([session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow());
  const agent = await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(agent.querySelector("[data-inbox-agent-composer]")).not.toBeNull());
  expect(within(agent).queryAllByRole("button", { name: "Cancel reply" }).length).toBe(0);
});

test("a comment thread whose root is deleted draws no box, and keeps the reply typed there", async () => {
  const user = userEvent.setup();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const readThread = serveCommentThread([comment("comment-1", "The retry budget is too small.")]);
  const client = renderCard(commentRow());
  const thread = await screen.findByTestId("inbox-thread-comment");
  const typed = "Raise it to five.";
  await user.click(await within(thread).findByRole("textbox", { name: "Reply" }));
  await user.paste(typed);

  readThread.mockResolvedValue({
    comment: comment("comment-1", "", {
      deleted_at: "2026-10-12T02:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
    }),
    replies: [],
  });
  await act(() => client.invalidateQueries({ queryKey: ["comment", "comment-1"] }));
  await waitFor(() => expect(thread.textContent).toContain("Deleted by alice"));
  const deleted = {
    box: within(thread).queryByRole("form", { name: "Comment composer" }) !== null,
    lines: within(thread)
      .queryAllByRole("status")
      .map((status) => status.textContent ?? "")
      .filter((text) => text.includes(typed)),
    send: within(thread).queryByRole("button", { name: "Send" }) !== null,
  };
  const discard = within(thread).queryByRole("button", { name: "Discard my draft" });
  if (discard !== null) await user.click(discard);
  expect({ deleted, discarded: thread.textContent?.includes(typed) }).toEqual({
    deleted: {
      box: false,
      lines: [
        `The comment by alice that your reply answered was deleted, so it takes no reply. Your reply is kept here:${typed}`,
      ],
      send: false,
    },
    discarded: false,
  });
});

function renderCards(threads: readonly MyReplyRow[]): (threads: readonly MyReplyRow[]) => void {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const tree = (rows: readonly MyReplyRow[]): ReactNode => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        {rows.map((row) => (
          <ThreadRowCard key={row.thread_id} thread={row} />
        ))}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(threads));
  return (next) => view.rerender(tree(next));
}

function cardOf(id: string): HTMLElement {
  const found = document
    .querySelector(`[data-inbox-thread="${id}"]`)
    ?.closest<HTMLElement>("[data-inbox-thread-card]");
  if (found === null || found === undefined) throw new Error(`no card for ${id}`);
  return found;
}

test("an Agent card shows nothing of a reply refused in another card of its session", async () => {
  listed([session]);
  spy(
    "listAgentMessages",
    ["1", "2"].map(
      (n) =>
        ({
          message: message(`message-${n}`, `Question ${n}`),
          replies: [
            message(`reply-${n}`, `Answer ${n}`, {
              author: { id: "planner", kind: "session" },
              created_at: "2026-10-12T01:00:00Z",
              in_reply_to: `message-${n}`,
            }),
          ],
        }) satisfies MessageRead
    )
  );
  const createAgentMessage = spyOn(api, "createAgentMessage")
    .mockRejectedValueOnce(
      new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused the message" })
    )
    .mockResolvedValue({} as never);
  restores.push(createAgentMessage);
  const first = plannerAgentRow();
  const second = agentRow("message-2", {
    ...first,
    reply: { ...first.reply, id: "reply-2" },
    thread_id: "message-2",
    unread_reply_ids: ["reply-2"],
  });
  const show = renderCards([first]);
  const user = userEvent.setup();

  await waitFor(() => expect(cardOf("message-1").querySelector("textarea")).not.toBeNull());
  const refusedCard = within(cardOf("message-1"));
  await user.click(refusedCard.getByRole("textbox", { name: "Comment" }));
  await user.paste("Reply meant for the first");
  await user.click(refusedCard.getByRole("button", { name: "Send" }));
  await refusedCard.findByText("Couldn't send — Dispatch refused the message");

  show([first, second]);
  const other = within(cardOf("message-2"));
  expect(other.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value).toBe("");
  expect(other.queryByRole("alert")).toBeNull();
  expect(other.queryByTestId("agent-send-held")).toBeNull();

  await user.click(refusedCard.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(2));
  expect(
    createAgentMessage.mock.calls.map(([sessionId, input]) => [sessionId, input.in_reply_to])
  ).toEqual([
    ["planner", "reply-1"],
    ["planner", "reply-1"],
  ]);
});

test("an Agent reply on a phone keeps its row, drawn read, and its reading view, and refreshes its conversation and Replies once", async () => {
  const phone = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const oldWidth = phone.innerWidth;
  phone.happyDOM.setViewport({ width: 390 });
  const first = plannerAgentRow();
  const next = agentRow("message-2", {
    ...first,
    reply: { ...first.reply, created_at: "2026-10-12T00:30:00Z", id: "reply-2" },
    thread_id: "message-2",
    unread: false,
    unread_count: 0,
    unread_reply_ids: [],
  });
  let served = [first, next];
  spy("whoAmI", { event_head: "0", kind: "user", login: "alice" });
  spy("getCredentialPending", { pending: [] });
  listed([session]);
  const listAgentMessages = spyOn(api, "listAgentMessages").mockResolvedValue([
    { message: message("message-1", "Question one"), replies: [] },
    { message: message("message-2", "Question two"), replies: [] },
  ]);
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (input) => ({
    as_of: "2026-10-12T01:00:00Z",
    limit: 200,
    offset: 0,
    rows: input?.state === "inbox" ? served : [],
    total: input?.state === "inbox" ? served.length : 0,
  }));
  const sent = Promise.withResolvers<Message>();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockReturnValue(sent.promise);
  restores.push(getInbox, listAgentMessages, listMyReplies, createAgentMessage);
  const { queryClient, unmount } = renderInbox();
  const invalidate = spyOn(queryClient, "invalidateQueries");
  const user = userEvent.setup();
  const readingRow = () =>
    screen.getByTestId("inbox-reading-view").getAttribute("data-inbox-reading-row");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["agent:message-1", "agent:message-2"]));
    const inboxThreadReads = () =>
      listMyReplies.mock.calls.filter(([input]) => input?.state === "inbox").length;
    expect(inboxThreadReads()).toBe(1);
    await user.click(shortRow("agent:message-1"));
    const view = within(await screen.findByTestId("inbox-reading-view"));
    const box = await view.findByRole("textbox", { name: "Comment" });
    await user.click(box);
    await user.paste("Another thought");
    const send = view.getByRole("button", { name: "Send" });
    await user.click(send);
    await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(1));
    await act(async () =>
      queryClient.invalidateQueries({ queryKey: inboxThreadsQuery().queryKey })
    );
    await waitFor(() => expect(inboxThreadReads()).toBe(2));
    expect(rowIds()).toEqual(["agent:message-1", "agent:message-2"]);
    expect(readingRow()).toBe("agent:message-1");
    expect(send).toHaveFocus();
    expect(send).toHaveAttribute("aria-disabled", "true");
    expect(shortRow("agent:message-1").querySelector('[aria-label="Unread"]')).not.toBeNull();
    served = [{ ...first, unread: false, unread_count: 0, unread_reply_ids: [] }, next];
    await act(async () =>
      sent.resolve(message("own-reply", "Another thought", { in_reply_to: "message-1" }))
    );

    await waitFor(() => expect(inboxThreadReads()).toBe(3));
    await waitFor(() => expect(box).toHaveValue(""));
    expect(readingRow()).toBe("agent:message-1");
    expect(screen.queryByText("This item left your Inbox.")).not.toBeInTheDocument();
    expect(rowIds()).toEqual(["agent:message-1", "agent:message-2"]);
    expect(shortRow("agent:message-1").querySelector('[aria-label="Unread"]')).toBeNull();
    expect(queryClient.getQueryState(inboxQuery().queryKey)?.dataUpdateCount).toBe(1);
    expect(getInbox).toHaveBeenCalledTimes(inboxThreadReads());
    expect(
      invalidate.mock.calls.filter(
        ([filters]) =>
          JSON.stringify(filters?.queryKey) ===
          JSON.stringify(agentMessagesQuery(session.session_id).queryKey)
      )
    ).toHaveLength(1);
    expect(createAgentMessage).toHaveBeenCalledTimes(1);
  } finally {
    invalidate.mockRestore();
    unmount();
    phone.happyDOM.setViewport({ width: oldWidth });
  }
});

test("an Agent card whose thread moves on under a refused reply says what its box can do", async () => {
  listed([session]);
  const answer = (id: string, body: string, at: string) =>
    message(id, body, {
      author: { id: "planner", kind: "session" },
      created_at: at,
      in_reply_to: "message-1",
    });
  const thread = (replies: Message[]): MessageRead[] => [
    { message: message("message-1", "Have a look at the build"), replies },
  ];
  const first = answer("reply-1", "Looked at it.", "2026-10-12T01:00:00Z");
  const list = spyOn(api, "listAgentMessages").mockResolvedValue(thread([first]));
  restores.push(list);
  const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(
    new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused the message" })
  );
  restores.push(createAgentMessage);
  const client = renderCard(plannerAgentRow());
  const user = userEvent.setup();

  await user.click(await screen.findByRole("textbox", { name: "Comment" }));
  await user.paste("Reply to the first answer");
  await user.click(screen.getByRole("button", { name: "Send" }));
  await screen.findByText("Couldn't send — Dispatch refused the message");

  list.mockResolvedValue(
    thread([first, answer("reply-2", "And one more thing.", "2026-10-12T02:00:00Z")])
  );
  await act(() => client.invalidateQueries());
  expect(
    await screen.findByText(
      "This message was written as a reply to an earlier message, and this box now replies to a newer one. Discard it to write a reply here."
    )
  ).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  expect(screen.getByRole("button", { name: "Discard draft" })).toBeTruthy();
  expect(createAgentMessage).toHaveBeenCalledTimes(1);
});

test("a selection in an Agent card's turns offers Quote reply and q puts it in the composer", async () => {
  listed([session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Which checks have you read?"),
      replies: [
        message("reply-1", "Both hold: the mirror keeps **one lease per shard**.", {
          author: { id: "planner", kind: "session" },
          created_at: "2026-10-12T01:00:00Z",
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  const user = userEvent.setup();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  function InboxHost(): ReactNode {
    useKeymapScope("inbox");
    useSelectionBarKeys("inbox");
    return (
      <>
        <ThreadRowCard thread={plannerAgentRow()} />
        <SelectedWordsBar />
      </>
    );
  }

  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <InboxHost />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  const composer = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
  const threadBody = await screen.findByTestId("inbox-thread-agent");
  const replyTurn = threadBody.querySelector(
    '[data-inbox-thread-turn="reply-1"] .dispatch-markdown'
  );
  if (replyTurn === null) throw new Error("reply turn not drawn");
  const range = document.createRange();
  range.selectNodeContents(replyTurn);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
  act(() => {
    document.dispatchEvent(new Event("selectionchange"));
  });

  const bar = await screen.findByRole("toolbar", { name: "Selected words" });
  expect(within(bar).getByRole("button", { name: /Quote reply/ })).toBeTruthy();

  await user.keyboard("q");
  await waitFor(() =>
    expect(composer.value).toBe("> Both hold: the mirror keeps **one lease per shard**.\n\n")
  );
  expect(document.activeElement).toBe(composer);
});

test("an Inbox comment item reads its own thread, not the issue's comments", async () => {
  const root = comment("comment-1", "Only this discussion.");
  const reply = comment("comment-2", "A reply in this discussion.", {
    created_at: "2026-10-12T01:00:00Z",
    reply_to: root.id,
  });
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const wide = spyOn(api, "listComments").mockResolvedValue([root, reply]);
  const thread = spyOn(api, "getComment").mockResolvedValue({ comment: root, replies: [reply] });
  restores.push(wide, thread);
  renderCard(commentRow());
  expect(await screen.findByText(reply.body)).toBeTruthy();
  expect(wide).not.toHaveBeenCalled();
  expect(thread.mock.calls[0]?.[0]).toBe(root.id);
});

test("an Inbox message item reads its own conversation, not the issue's messages", async () => {
  const onIssue = { issue_key: "CORE-1", target: null };
  const root = message("message-1", "Only this conversation.", onIssue);
  const reply = message("message-2", "A reply in this conversation.", {
    ...onIssue,
    created_at: "2026-10-12T01:00:00Z",
    in_reply_to: root.id,
  });
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const wide = spyOn(api, "listIssueMessages").mockResolvedValue([
    { message: root, replies: [reply] },
  ]);
  const conversation = spyOn(api, "getMessage").mockResolvedValue({
    message: root,
    replies: [reply],
  });
  restores.push(wide, conversation);
  renderCard(
    commentRow({ kind: "message", ref: "/issues/CORE-1?message=message-1", thread_id: root.id })
  );
  expect(await screen.findByText(reply.body)).toBeTruthy();
  expect(wide).not.toHaveBeenCalled();
  expect(conversation.mock.calls[0]?.slice(0, 2)).toEqual(["CORE-1", root.id]);
});

test("opening earlier Inbox replies updates the button before drawing the replies", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "The question."),
    comment("comment-2", "Earlier answer.", {
      created_at: "2026-10-12T00:15:00Z",
      reply_to: "comment-1",
    }),
    comment("comment-middle", "Middle answer.", {
      created_at: "2026-10-12T00:45:00Z",
      reply_to: "comment-1",
    }),
    comment("comment-3", "Newest answer.", {
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  renderCard(commentRow());
  const disclosure = await screen.findByRole("button", { name: "Show 1 earlier reply" });
  const releaseFrame = holdFrames();
  try {
    act(() => {
      disclosure.focus();
      disclosure.click();
    });
    expect(disclosure).toHaveAttribute("aria-expanded", "true");
    expect(disclosure).toHaveFocus();
    expect(screen.queryByText("Earlier answer.")).toBeNull();
    expect(screen.getByText("Newest answer.")).toBeTruthy();
  } finally {
    await releaseFrame();
  }
  expect(await screen.findByText("Earlier answer.")).toBeTruthy();
  expect(disclosure).toHaveFocus();
});

// If this test fails because it is brittle, delete it.
test("ThreadBody keeps its place for an order given after it opened", async () => {
  const user = userEvent.setup();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const reply = (id: string, body: string, hour: number) =>
    comment(id, body, {
      author: { id: "bob", kind: "user" },
      created_at: `2026-10-12T0${hour}:00:00Z`,
      reply_to: "comment-1",
    });
  serveCommentThread([
    comment("comment-1", "The retry budget is too small."),
    reply("comment-2", "First reply.", 1),
    reply("comment-3", "Second reply.", 2),
    reply("comment-4", "Third reply.", 3),
    reply("comment-5", "Fourth reply.", 4),
  ]);
  const column = readingColumn();
  restores.push(
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      if (this === column) {
        return {
          bottom: COLUMN_TOP + COLUMN_HEIGHT,
          height: COLUMN_HEIGHT,
          top: COLUMN_TOP,
        } as DOMRect;
      }
      const holdsUnread = this.querySelector("[data-inbox-thread-first-unread]") !== null;
      const top = COLUMN_TOP + (holdsUnread ? UNREAD_BELOW : 0) - column.scrollTop;
      return { bottom: top + 100, height: 100, top } as DOMRect;
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  try {
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <OrderPicker />
          <ThreadBody
            openAtFirstUnread
            thread={commentRow({
              read_through: "2026-10-12T02:30:00Z",
              reply: {
                author: { id: "bob", kind: "user" },
                created_at: "2026-10-12T04:00:00Z",
                first_line: "Fourth reply.",
                id: "comment-5",
                kind: "reply",
              },
              unread_count: 2,
            })}
          />
        </QueryClientProvider>
      </MemoryRouter>,
      { container: column }
    );
    const body = await screen.findByTestId("inbox-thread-comment");
    const turns = () =>
      [...body.querySelectorAll("[data-inbox-thread-turn]")].map((turn) =>
        turn.getAttribute("data-inbox-thread-turn")
      );

    await waitFor(() => expect(turns()).toEqual(["comment-1", "comment-4", "comment-5"]));
    await waitFor(() => expect(column.scrollTop).toBe(UNREAD_BELOW));
    expect(
      body.querySelector("[data-inbox-thread-first-unread]")?.getAttribute("data-inbox-thread-turn")
    ).toBe("comment-4");

    column.scrollTop = 0;
    await user.click(screen.getByRole("button", { name: "Newest first" }));
    expect(turns()).toEqual(["comment-1", "comment-5", "comment-4"]);
    await user.click(screen.getByRole("button", { name: "Oldest first" }));
    expect(turns()).toEqual(["comment-1", "comment-4", "comment-5"]);
    expect(column.scrollTop).toBe(0);

    await user.click(screen.getByRole("button", { name: "Show 2 earlier replies" }));
    await waitFor(() =>
      expect(turns()).toEqual(["comment-1", "comment-2", "comment-3", "comment-4", "comment-5"])
    );
    await user.click(screen.getByRole("button", { name: "Newest first" }));
    expect(screen.getByRole("button", { name: "Show fewer replies" })).toBeTruthy();
    expect(turns()).toEqual(["comment-1", "comment-5", "comment-4", "comment-3", "comment-2"]);
  } finally {
    cleanup();
    column.remove();
  }
});

test("the agent-turn Markdown keeps the ellipsis rule on a retained edit", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const ask = answeredAsk({
    id: "agent-ask",
    question: "An exceptionally long question title ".repeat(14),
  });
  client.setQueryData(["ask", ask.id], askRead(ask));
  const draw = (trailing: string) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={`Read dispatch://CORE-1/ask/agent-ask. ${trailing}.`}
          preservePaintedNodes
          softBreaks="line"
          surface="agent-turn-text"
          wholeText
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw("Before"));
  const anchor = await view.findByRole("link", { name: /…$/ });
  expect(anchor.nextSibling?.textContent).toBe(" Before.");
  view.rerender(draw("After"));
  await waitFor(() => expect(anchor.nextSibling?.textContent).toBe(" After."));
  expect(view.getByRole("link", { name: /…$/ })).toBe(anchor);
});

const REPLY_BOXES: readonly [
  body: string,
  what: string,
  name: string,
  draw: () => (ending: Error) => unknown,
][] = [
  [
    "a comment thread",
    "this thread",
    "Reply",
    () => {
      spy("getIssue", { closed_at: null });
      const read = serveCommentThread([comment("comment-1", "The retry budget is too small.")]);
      answerIssueComments().mockResolvedValue(
        comment("own-reply", "Raise it to five.", { reply_to: "comment-1" })
      );
      renderCard(commentRow({ unread: false, unread_count: 0 }));
      return (ending: Error) => read.mockRejectedValue(ending);
    },
  ],
  [
    "a message thread",
    "this thread",
    "Reply",
    () => {
      const onIssue = { issue_key: "CORE-1", target: null };
      spy("getIssue", { closed_at: null });
      const read = spyOn(api, "getMessage").mockResolvedValue({
        message: message("message-1", "Have a look at the build", onIssue),
        replies: [],
      });
      restores.push(read);
      spy(
        "createMessage",
        message("own-reply", "Raise it to five.", { ...onIssue, in_reply_to: "message-1" })
      );
      renderCard(
        commentRow({
          kind: "message",
          ref: "/issues/CORE-1?message=message-1",
          thread_id: "message-1",
          unread: false,
          unread_count: 0,
        })
      );
      return (ending: Error) => read.mockRejectedValue(ending);
    },
  ],
  [
    "an ask thread",
    "this thread",
    "Reply",
    () => {
      const { ask, read: answered } = askWithReply();
      const read = spyOn(api, "getAsk").mockResolvedValue(answered);
      restores.push(read);
      spy("getIssueSubscribers", []);
      answerIssueComments().mockResolvedValue(
        comment("own-reply", "Raise it to five.", { ask_id: ask.id })
      );
      renderCard(
        commentRow({
          kind: "ask",
          ref: `/issues/CORE-1?ask=${ask.id}`,
          thread_id: ask.id,
          unread: false,
          unread_count: 0,
        })
      );
      return (ending: Error) => read.mockRejectedValue(ending);
    },
  ],
  [
    "an Agent conversation",
    "this conversation",
    "Comment",
    () => {
      listed([session]);
      const read = spyOn(api, "listAgentMessages").mockResolvedValue([
        { message: message("message-1", "Have a look at the build"), replies: [] },
      ]);
      restores.push(read);
      spy(
        "createAgentMessage",
        message("own-reply", "Raise it to five.", { in_reply_to: "message-1" })
      );
      renderCard(plannerAgentRow({ unread: false, unread_count: 0, unread_reply_ids: [] }));
      return (ending: Error) => read.mockRejectedValue(ending);
    },
  ],
];

test.each(REPLY_BOXES)(
  "the reply box of %s keeps the focus, and the page, when the read after its send gets no answer",
  async (_body, what, name, draw) => {
    const user = userEvent.setup();
    restores.push({ mockRestore: emulateChromiumFocusFixup() });
    const failReads = draw();
    const box = await screen.findByRole("textbox", { name });
    act(() => box.focus());
    await user.paste("Raise it to five.");
    failReads(noAnswer());
    await user.keyboard("{Control>}{Enter}{/Control}");
    await screen.findByText(`Could not refresh ${what}. Showing what was last loaded.`);
    await afterFrameAndTasks();
    expectKept(what, box, name);
    expect(screen.getAllByText(/^Could not (load|refresh) /)).toHaveLength(1);
  }
);

test.each(REPLY_BOXES)(
  "the reply box of %s hands the focus to a control that stays in the card when Dispatch refuses the read after its send",
  async (_body, what, name, draw) => {
    const user = userEvent.setup();
    restores.push({ mockRestore: emulateChromiumFocusFixup() });
    const failReads = draw();
    const box = await screen.findByRole("textbox", { name });
    act(() => box.focus());
    await user.paste("Raise it to five.");
    failReads(refusal());
    await user.keyboard("{Control>}{Enter}{/Control}");
    const error = `Could not load ${what}.`;
    await screen.findByText(error);
    await afterFrameAndTasks();
    expect(screen.getAllByText(/^Could not (load|refresh) /)).toHaveLength(1);
    expect(box).not.toBeInTheDocument();
    const card = screen.getByText(error).closest("[data-inbox-thread-card]");
    expect(card?.contains(document.activeElement), document.activeElement?.tagName).toBe(true);
  }
);
