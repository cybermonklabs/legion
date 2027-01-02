import { afterEach, beforeAll, expect, type Mock, spyOn } from "bun:test";
import type {
  Agent,
  Ask,
  Comment,
  CommentDelivery,
  CommentRead,
  CommentWithTrees,
  InboxRow,
  IssueDetails,
  Message,
  MessageDelivery,
  MessageRead,
  MyReplyRow,
  MyReplyThreadRow,
  ReferenceQuestions,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { agentRow as agentCommentRow, movedMessage } from "../../__tests__/comment-fixture";
import { onFakeClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, holdFrames, nextFrame } from "../../__tests__/frames";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { expectKept, noAnswer, refusal } from "../../__tests__/kept-page";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerRequests } from "../../__tests__/network";
import { statesOf } from "../../__tests__/registry-states";
import { answerIssueComments, answerThreadReads } from "../../__tests__/send-answers";
import { test } from "../../__tests__/unmounting-test";
import { issueCheckInQuery, threadRemindersQuery } from "../../api/check-ins";
import { ApiError, api, type MyInboxRead } from "../../api/client";
import {
  agentCommentsQuery,
  askThreadQuery,
  inboxQuery,
  inboxThreadsQuery,
  issueQuery,
} from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { AgentCommentRow } from "../../api/read-shapes";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useKeymapScope } from "../../hooks/keymap";
import { thePageLeftItThere } from "../../lib/readers-place";
import { sendStatusMarks } from "../agent-view/send-status";
import { deliveryAttempts } from "../agents/attempts";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { deliveryHeadline } from "../conversation/delivery-headline";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { MarkdownBody } from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { useReferenceQuery } from "../refs/reference-queries";
import {
  MarginReadTogether,
  OPENING_PAUSE_MS,
  PageReadTogether,
  usePageReadsPending,
} from "../refs/reference-reads-together";
import { commentQuery } from "../refs/reference-target";
import { WHOLE_TEXT } from "../refs/task-comments";
import { OrderPicker } from "../threads/order-picker-fixture";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { agentRow, plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { SelectedWordsBar } from "../threads/SelectedWordsBar";
import { ASK_CARD_FRAME, AskCard } from "./AskCard";
import { AskAssignWritesProvider } from "./AssignToMe";
import { answeredAsk, thread as askRead, firstAnswer, openAsk } from "./ask-card-fixture";
import { AnsweredCard } from "./DonePane";
import { answerEntry, dismissedAskThread, answeredAsk as doneAnswered } from "./done-fixture";
import { renderInbox, rowIds, shortRow } from "./inbox-page-fixture";
import { ThreadBody } from "./ThreadBody";
import { ThreadRowCard } from "./ThreadRowCard";
import { AskSnoozeWritesProvider } from "./useAskSnooze";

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

function conversations(reads: readonly MessageRead[]): void {
  restores.push(spyOn(api, "listAgentComments").mockResolvedValue(reads.map(agentCommentRow)));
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

function comment(
  id: string,
  body: string,
  overrides: Partial<CommentWithTrees> = {}
): CommentWithTrees {
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    direct_session_id: null,
    broadcast_id: null,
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

function renderCard(
  thread: MyReplyRow,
  client: QueryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  seed?: (client: QueryClient) => void
): QueryClient {
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  seed?.(client);
  const tree: ReactNode = (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <main>
          <AskSnoozeWritesProvider>
            <AskAssignWritesProvider>
              <ThreadRowCard thread={thread} />
            </AskAssignWritesProvider>
          </AskSnoozeWritesProvider>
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
  conversations([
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
  expect(within(turns[1] as HTMLElement).getByRole("img", { name: "Unread" })).toBeTruthy();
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
  conversations([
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

function readMessageSentAs(...deliveries: readonly Partial<MessageDelivery>[]): void {
  listed([session]);
  conversations([
    {
      message: message("message-1", "Have a look at the build", {
        deliveries: deliveries.map((attempt, index) => ({
          ...messageDeliveryFields(),
          attempt: index + 1,
          created_at: "2026-10-12T01:00:01Z",
          delivery: "steer",
          envelope_id: null,
          error: null,
          message_id: "message-1",
          reply_id: null,
          session_id: "planner",
          state: "sent",
          ...attempt,
        })),
      }),
      replies: [],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));
}

test("a message that failed before the session accepted it says why once, beside its retry", async () => {
  readMessageSentAs({ error: "the session did not answer", state: "failed" });

  expect(await screen.findByRole("button", { name: /^Retry/ })).toBeVisible();
  expect(document.body.textContent?.split("the session did not answer")).toHaveLength(2);
  expect(screen.queryByTestId("agent-reply-refused")).not.toBeInTheDocument();
});

test("another session's attempt leaves no note in this session's thread", async () => {
  readMessageSentAs(
    { accepted_as: "user_turn" },
    { accepted_as: "user_turn", error: "refused", session_id: "builder", state: "failed" }
  );

  expect(await screen.findByTestId("agent-reply-accepted")).toHaveTextContent(
    "Accepted as a turn of the live conversation, not yet confirmed in it."
  );
  expect(screen.queryByTestId("agent-reply-refused")).not.toBeInTheDocument();
});

test("another session's answer does not confirm a message in this session's thread", async () => {
  readMessageSentAs({ accepted_as: "user_turn" }, { reply_id: "reply-1", session_id: "builder" });

  expect(await screen.findByTestId("agent-reply-accepted")).toHaveTextContent(
    "Accepted as a turn of the live conversation, not yet confirmed in it."
  );
});

const TAKEN_AT = "2026-10-12T01:00:01Z";

const TAKEN_STORES = {
  "no receipt": {},
  pending: { write_receipt: "pending" },
  unconfirmed: { write_receipt: "unconfirmed" },
  written: { write_receipt: "written" },
  not_written: { write_receipt: "not_written" },
  "not_written, then an answer": { reply_id: "reply-1", write_receipt: "not_written" },
  "not_written, then a failure": {
    error: "The session refused the turn",
    state: "failed",
    write_receipt: "not_written",
  },
  "not_written, then a withdrawal": {
    withdrawn_at: "2026-10-12T01:00:06Z",
    write_receipt: "not_written",
  },
} as const satisfies Record<string, Partial<CommentDelivery>>;

function takenRow(stored: keyof typeof TAKEN_STORES): AgentCommentRow {
  const row = agentCommentRow({
    message: message("message-1", "Have a look at the build", {
      deliveries: [
        {
          ...messageDeliveryFields(),
          accepted_as: "user_turn",
          accepted_at: "2026-10-12T01:00:05Z",
          attempt: 1,
          created_at: TAKEN_AT,
          delivery: "steer",
          envelope_id: "envelope-1",
          error: null,
          message_id: "message-1",
          reply_id: null,
          session_id: "planner",
          state: "sent",
        },
      ],
    }),
    replies: [],
  } satisfies MessageRead);
  const deliveries = (row.deliveries ?? []).map((tried) => ({
    ...tried,
    ...TAKEN_STORES[stored],
  }));
  return { ...row, deliveries };
}

const TAKEN_PLACES = {
  "the Inbox conversation": async (row: AgentCommentRow) => {
    listed([session]);
    restores.push(spyOn(api, "listAgentComments").mockResolvedValue([row]));
    renderCard(plannerAgentRow({ unread_reply_ids: [] }));
    const live = await screen.findByRole("link", { name: "Live view" });
    return live.parentElement?.querySelector("span")?.textContent ?? "(no note)";
  },
  "a message card": async (row: AgentCommentRow) => {
    const [attempt] = deliveryAttempts(row.deliveries ?? [], "planner");
    return deliveryHeadline(undefined, attempt, "planner", false).parts.join("");
  },
  "the live view": async (row: AgentCommentRow) => {
    const marks = sendStatusMarks(row, {
      listed: true,
      now: Date.parse(TAKEN_AT) + 5_000,
      reportsSaved: false,
      rowsSince: undefined,
      sessionId: "planner",
      state: undefined,
      storedById: new Map(),
      watched: true,
    });
    const note = marks.sendStatus ?? "(no note)";
    return marks.sendAgainBody === undefined ? note : `${note} + Send again`;
  },
};

const UNCONFIRMED_TURN = "Accepted as a turn of the live conversation, not yet confirmed in it.";
const CONFIRMED_TURN = "Accepted as a turn of the live conversation.";
const UNCONFIRMED_CARD = "Accepted by planner (Send), not yet confirmed in its conversation";
const UNCONFIRMED_LIVE = "Accepted by this session (Send), not yet confirmed in its conversation";
const NOT_WRITTEN = "The session reported that this message is not in its conversation.";
const ANSWERED_ERROR = "The session answered: The session refused the turn";
const WITHDRAWN = "A stop withdrew this message before it ran.";

test.each([
  ["no receipt", "the Inbox conversation", UNCONFIRMED_TURN],
  ["no receipt", "a message card", UNCONFIRMED_CARD],
  ["no receipt", "the live view", UNCONFIRMED_LIVE],
  ["pending", "the Inbox conversation", UNCONFIRMED_TURN],
  ["pending", "a message card", UNCONFIRMED_CARD],
  ["pending", "the live view", UNCONFIRMED_LIVE],
  ["unconfirmed", "the Inbox conversation", UNCONFIRMED_TURN],
  ["unconfirmed", "a message card", UNCONFIRMED_CARD],
  ["unconfirmed", "the live view", UNCONFIRMED_LIVE],
  ["written", "the Inbox conversation", CONFIRMED_TURN],
  ["written", "a message card", "Accepted by planner (Send)"],
  ["written", "the live view", "(no note)"],
  ["not_written", "the Inbox conversation", NOT_WRITTEN],
  ["not_written", "a message card", NOT_WRITTEN],
  ["not_written", "the live view", `${NOT_WRITTEN} + Send again`],
  ["not_written, then an answer", "the Inbox conversation", CONFIRMED_TURN],
  ["not_written, then an answer", "the live view", "(no note)"],
  ["not_written, then a failure", "the Inbox conversation", ANSWERED_ERROR],
  ["not_written, then a failure", "a message card", ANSWERED_ERROR],
  ["not_written, then a failure", "the live view", ANSWERED_ERROR],
  ["not_written, then a withdrawal", "the Inbox conversation", WITHDRAWN],
  ["not_written, then a withdrawal", "a message card", WITHDRAWN],
  ["not_written, then a withdrawal", "the live view", "(no note)"],
] as const)("a taken direct post with %s says in %s: %s", async (stored, place, words) => {
  expect(await TAKEN_PLACES[place](takenRow(stored))).toBe(words);
});

const KEPT_FOR_ROLE = { session_id: "", state: "queued" } as const;

test.each([
  {
    attempt: "was withdrawn",
    first: { withdrawn_at: "2026-10-12T01:00:02Z" },
    words: "A stop withdrew this message before it ran.",
  },
  {
    attempt: "was accepted and answered",
    first: { accepted_as: "user_turn", reply_id: "reply-1" },
    words: "Accepted as a turn of the live conversation.",
  },
  {
    attempt: "was accepted and failed",
    first: { accepted_as: "user_turn", error: "the process ended", state: "failed" },
    words: "Failed: the process ended",
  },
] as const)(
  "a message that $attempt here keeps its note while a later attempt waits for the role",
  async ({ first, words }) => {
    readMessageSentAs(first, KEPT_FOR_ROLE);

    expect(await screen.findByText(words, { exact: false })).toBeVisible();
  }
);

test("a session the live list no longer holds says so and offers no composer", async () => {
  await warmMarkdownRenderer();
  listed([]);
  conversations([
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

test("an Agent reply box keeps its words and the focus when the list that @ asks for gets no answer, and goes once a list no longer has the session", async () => {
  const stopFocusFixup = emulateChromiumFocusFixup();
  listed([session]);
  const list = Promise.withResolvers<Agent[]>();
  const listAgents = api.listAgents as Mock<typeof api.listAgents>;
  listAgents.mockReturnValue(list.promise);
  spy("listUsers", []);
  conversations([
    { message: message("message-1", "Have a look"), replies: [] } satisfies MessageRead,
  ]);
  const user = userEvent.setup();
  try {
    const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
    const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.keyboard("Ask @");
    await waitFor(() => expect(listAgents).toHaveBeenCalledTimes(1));
    await act(async () => list.reject(noAnswer()));
    await afterFrameAndTasks();
    expect(client.getQueryState(["agents"])?.status).toBe("error");
    expect(screen.getByRole("textbox", { name: "Comment" })).toBe(field);
    expect(field).toHaveFocus();
    expect(field.value).toBe("Ask @");
    expect(screen.queryByTestId("agent-session-ended")).not.toBeInTheDocument();

    await user.keyboard("{Backspace}");
    (api.listAgentStates as Mock<typeof api.listAgentStates>).mockImplementation(statesOf([]));
    await act(() => client.refetchQueries());
    expect(await screen.findByTestId("agent-session-ended")).toBeInTheDocument();
    expect(field).not.toBeInTheDocument();
  } finally {
    stopFocusFixup();
  }
});

test.each([
  ["stays when the new list has it", [session], true],
  ["goes when the new list lacks it too", [], false],
] as const)(
  "an Agent reply box stays when @ turns to a list from before the agent started, and %s",
  async (_name, answer, stays) => {
    const stopFocusFixup = emulateChromiumFocusFixup();
    const earlier: Agent = { ...session, session_id: "earlier", title: "Earlier" };
    listed([session]);
    const list = Promise.withResolvers<Agent[]>();
    const listAgents = api.listAgents as Mock<typeof api.listAgents>;
    listAgents.mockReturnValue(list.promise);
    spy("listUsers", []);
    conversations([
      { message: message("message-1", "Have a look"), replies: [] } satisfies MessageRead,
    ]);
    const user = userEvent.setup();
    try {
      const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }), undefined, (cache) =>
        cache.setQueryData(["agents"], [earlier], { updatedAt: Date.now() - 60_000 })
      );
      const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      await user.click(field);
      await user.keyboard("Ask @");
      await waitFor(() => expect(listAgents).toHaveBeenCalledTimes(1));
      await afterFrameAndTasks();
      expect(screen.getByRole("textbox", { name: "Comment" })).toBe(field);
      expect(field).toHaveFocus();
      expect(field.value).toBe("Ask @");
      expect(screen.queryByTestId("agent-session-ended")).not.toBeInTheDocument();

      await act(async () => list.resolve([earlier, ...answer]));
      await afterFrameAndTasks();
      if (stays) {
        expect(screen.getByRole("textbox", { name: "Comment" })).toBe(field);
        expect(field).toHaveFocus();
        expect(field.value).toBe("Ask @");
      } else {
        expect(field).not.toBeInTheDocument();
        (api.listAgentStates as Mock<typeof api.listAgentStates>).mockImplementation(statesOf([]));
        await act(() => client.refetchQueries());
        expect(await screen.findByTestId("agent-session-ended")).toBeInTheDocument();
        expect(screen.queryByRole("textbox", { name: "Comment" })).not.toBeInTheDocument();
      }
    } finally {
      stopFocusFixup();
    }
  }
);

test("a listed session that advertises no delivery mode warns above its composer", async () => {
  listed([{ ...session, capabilities: [] }]);
  conversations([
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
  conversations([
    { message: message("message-1", "Have a look"), replies: [] } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));

  await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(screen.getByText("Takes no messages")).toBeTruthy());
  expect(screen.getByTestId("agent-takes-no-messages").textContent).toBe(
    "This session advertises no delivery mode, so a message sent here records a failed attempt. None of the capabilities it lists is a delivery mode this Dispatch knows."
  );
});

test("a listed session known by its record alone, with no capabilities, warns of nothing", async () => {
  listed([{ ...session, capabilities: [], from_record: true, state: "unresponsive" }]);
  conversations([
    { message: message("message-1", "Have a look"), replies: [] } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));

  await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(document.querySelector("[data-inbox-agent-composer]")).not.toBeNull());
  expect(screen.queryByText("Takes no messages")).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-takes-no-messages")).not.toBeInTheDocument();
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

test("a thread card in the list draws its reply count and thread order, as the pane's card does", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "The retry budget is too small."),
    comment("comment-2", "Agreed.", {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
    comment("comment-3", "Raise it to five.", {
      author: { id: "carol", kind: "user" },
      created_at: "2026-10-12T02:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  renderCard(commentRow());

  const body = await screen.findByTestId("inbox-thread-comment");
  const head = await waitFor(() => {
    const drawn = body.querySelector<HTMLElement>("[data-thread-head]");
    if (drawn === null) throw new Error("the card drew no replies head");
    return drawn;
  });
  expect(head.textContent).toContain("2 replies");
  expect(within(head).getByRole("button", { name: "Thread order: Oldest first" })).toBeTruthy();
});

test("a thread card in the list draws its row's subject in the first message's place while the thread is read, over the error and Retry when it cannot be, and adds no heading", async () => {
  await warmMarkdownRenderer();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const subject = "Which server should be restarted?";
  const refused = Promise.withResolvers<never>();
  const read = spyOn(api, "getComment").mockReturnValueOnce(refused.promise);
  restores.push(read);
  renderCard(commentRow({ subject }));

  const body = await screen.findByTestId("inbox-thread-comment");
  const words = await within(body).findByText(subject);
  expect(words.closest("[data-inbox-thread-turn]")).not.toBeNull();
  expect(within(body).getByRole("status", { name: "Opening the thread" })).toBeVisible();
  await act(async () => refused.reject(new ApiError(503, {})));
  const failure = await within(body).findByRole("alert");
  expect(failure).toHaveTextContent("Could not load this thread.");
  expect(within(body).getAllByText(subject)).toEqual([words]);

  read.mockResolvedValue({
    comment: comment("comment-1", subject),
    replies: [comment("comment-2", "Agreed.", { reply_to: "comment-1" })],
  });
  await userEvent.setup().click(within(failure).getByRole("button", { name: "Retry" }));
  expect(await within(body).findByText("Agreed.")).toBeVisible();
  expect(within(body).queryByRole("alert")).toBeNull();
  expect(within(body).getAllByText(subject)).toEqual([words]);
  expect(within(body).queryAllByRole("heading")).toHaveLength(0);
});

function turnHeads(body: HTMLElement): string[] {
  return [...body.querySelectorAll("[data-inbox-thread-turn]")].map(
    (turn) => turn.querySelector("[data-reply-byline]")?.textContent ?? ""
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
  conversations([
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

async function replyHead(container: HTMLElement, selector: string): Promise<HTMLElement> {
  return await waitFor(() => {
    const head = container.querySelector<HTMLElement>(selector);
    if (head === null) throw new Error(`the thread drew no ${selector}`);
    return head;
  });
}

test("an ask's reply in an Inbox thread heads its line with the author, on, the issue's key and the time", async () => {
  const { ask, read } = askWithReply();
  spy("getAsk", read);
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getIssueSubscribers", { rows: [] });
  renderCard(commentRow({ kind: "ask", ref: `/issues/CORE-1?ask=${ask.id}`, thread_id: ask.id }));

  const head = await replyHead(
    await screen.findByTestId("inbox-thread-ask"),
    "[data-reply] [data-reply-byline]"
  );
  expect(head.textContent).toMatch(/^bob on CORE-1 · \S/);
  const key = within(head).getByRole("link", { name: "CORE-1 Fix the thing" });
  expect([key.textContent, key.getAttribute("href"), key.getAttribute("title")]).toEqual([
    "CORE-1",
    "/issues/CORE-1",
    "Fix the thing",
  ]);
});

test("the same ask card drawn without what its thread is on names no issue in its reply's head", async () => {
  const { ask, read } = askWithReply();
  spy("getIssueSubscribers", { rows: [] });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AskCard ask={ask} initialThread={read} thread="inline" variant="full" />
      </QueryClientProvider>
    </MemoryRouter>
  );

  const head = await replyHead(view.container, "[data-reply] > p:last-child");
  expect(head.textContent).toMatch(/^bob · \S/);
  expect(within(head).queryAllByRole("link", { name: "CORE-1 Fix the thing" })).toHaveLength(0);
});

for (const state of ["open", "answered"] as const) {
  test(`an ${state} ask's thread card draws one head band and one card frame`, async () => {
    const ask =
      state === "open" ? openAsk({ issue_key: "CORE-1" }) : answeredAsk({ issue_key: "CORE-1" });
    spy("getAsk", { ...askRead(ask), replies: [] });
    spy("getIssue", { closed_at: null } as unknown as IssueDetails);
    spy("getIssueSubscribers", { rows: [] });
    renderCard(commentRow({ kind: "ask", ref: `/issues/CORE-1?ask=${ask.id}`, thread_id: ask.id }));

    const card = await waitFor(() => {
      const drawn = document.querySelector<HTMLElement>("[data-inbox-thread-card]");
      if (drawn?.querySelector(`[data-ask-card="${ask.id}"]`) == null) {
        throw new Error("the card drew no ask");
      }
      return drawn;
    });
    const frameClasses = ASK_CARD_FRAME.split(" ");
    const frames = [card, ...card.querySelectorAll<HTMLElement>("*")].filter((element) =>
      frameClasses.every((name) => element.classList.contains(name))
    );
    expect(card.querySelectorAll("[data-ask-card-head]")).toHaveLength(1);
    expect(frames).toEqual([card]);
  });
}

for (const state of ["open", "answered"] as const) {
  test(`an ${state} ask's thread card keeps ${state === "open" ? "the ask's urgency" : "no end word, since its band shows the answer,"} and its session in its one head`, async () => {
    const author = { id: "planner", kind: "session" } as const;
    const ask =
      state === "open"
        ? openAsk({ author, issue_key: "CORE-1", urgency: "high" })
        : answeredAsk({ author, issue_key: "CORE-1" });
    spy("getAsk", { ...askRead(ask), replies: [] });
    spy("getIssue", { closed_at: null } as unknown as IssueDetails);
    spy("getIssueSubscribers", { rows: [] });
    renderCard(commentRow({ kind: "ask", ref: `/issues/CORE-1?ask=${ask.id}`, thread_id: ask.id }));

    const head = await waitFor(() => {
      const card = document.querySelector<HTMLElement>("[data-inbox-thread-card]");
      if (card?.querySelector(`[data-ask-card="${ask.id}"]`) == null) {
        throw new Error("the card drew no ask");
      }
      if (state === "answered" && card.querySelector("[data-ask-result-headline]") === null) {
        throw new Error("the card drew no answer yet");
      }
      const heads = card.querySelectorAll<HTMLElement>("[data-ask-card-head]");
      if (heads.length !== 1) throw new Error(`the card drew ${heads.length} heads`);
      return heads[0] as HTMLElement;
    });
    expect(
      state === "open"
        ? head.querySelector("[data-ask-head-urgency]")?.textContent
        : (head.querySelector("[data-ask-state]")?.textContent ?? null)
    ).toBe(state === "open" ? "High" : null);
    await userEvent.setup().click(within(head).getByRole("button", { name: /^More/u }));
    expect(screen.getByRole("menuitem", { name: "Copy session ID planner" })).toBeInTheDocument();
  });
}

for (const [state, chevron] of [
  ["open", true],
  ["answered", false],
  ["resolved", false],
] as const) {
  test(`an ${state} ask's thread card draws its priority ${chevron ? "with" : "without"} a chevron, as the ask's own head does, and keeps it a named button`, async () => {
    const ask = state === "open" ? openAsk({ issue_key: "CORE-1" }) : settledAsk(state, "high");
    spy("getAsk", { ...askRead(ask), replies: [] });
    spy("getIssue", { closed_at: null } as unknown as IssueDetails);
    spy("getIssueSubscribers", { rows: [] });
    renderCard(commentRow({ kind: "ask", ref: `/issues/CORE-1?ask=${ask.id}`, thread_id: ask.id }));

    const priority = await waitFor(() => {
      const card = document.querySelector<HTMLElement>("[data-inbox-thread-card]");
      if (card?.querySelector(`[data-ask-card="${ask.id}"]`) == null) {
        throw new Error("the card drew no ask");
      }
      const head = card.querySelector<HTMLElement>("[data-ask-card-head]");
      if (
        state !== "open" &&
        card.querySelector("[data-ask-result-headline], [data-ask-card-head] [data-ask-state]") ===
          null
      ) {
        throw new Error("the card drew no settled record yet");
      }
      const control = head?.querySelector<HTMLElement>("[data-ask-head-priority]");
      if (control == null) throw new Error("the head drew no priority");
      return control;
    });
    const button = within(priority).getByRole("button", { name: /^Priority of CORE-1/u });
    expect(button.querySelectorAll("svg")).toHaveLength(chevron ? 2 : 1);
    act(() => button.focus());
    expect(button).toHaveFocus();
  });
}

test("a comment thread's card, which holds no ask, draws its priority with a chevron", async () => {
  serveCommentThread([comment("comment-1", "The retry budget"), comment("comment-2", "Agreed.")]);
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  renderCard(commentRow());

  const priority = await waitFor(() => {
    const control = document.querySelector<HTMLElement>(
      "[data-inbox-thread-card] [data-ask-card-head] [data-ask-head-priority]"
    );
    if (control === null) throw new Error("the head drew no priority");
    return control;
  });
  const button = within(priority).getByRole("button", { name: /^Priority of CORE-1/u });
  expect(button.querySelectorAll("svg")).toHaveLength(2);
});

test("an ask's thread card names its head's More for the ask's question, as the ask's own head does", async () => {
  const ask = answeredAsk({ issue_key: "CORE-1" });
  spy("getAsk", { ...askRead(ask), replies: [] });
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getIssueSubscribers", { rows: [] });
  renderCard(commentRow({ kind: "ask", ref: `/issues/CORE-1?ask=${ask.id}`, thread_id: ask.id }));

  const head = await waitFor(() => {
    const card = document.querySelector<HTMLElement>("[data-inbox-thread-card]");
    if (card?.querySelector(`[data-ask-card="${ask.id}"]`) == null) {
      throw new Error("the card drew no ask");
    }
    const heads = card.querySelectorAll<HTMLElement>("[data-ask-card-head]");
    if (heads.length !== 1) throw new Error(`the card drew ${heads.length} heads`);
    return heads[0] as HTMLElement;
  });
  expect(
    await within(head).findByRole("button", { name: "More for CORE-1: Which release path?" })
  ).toBeDefined();
});

function threadCardHead(askId?: string): HTMLElement {
  const card = document.querySelector<HTMLElement>("[data-inbox-thread-card]");
  if (askId !== undefined && card?.querySelector(`[data-ask-card="${askId}"]`) == null) {
    throw new Error("the card drew no ask");
  }
  const heads = card?.querySelectorAll<HTMLElement>("[data-ask-card-head]") ?? [];
  if (heads.length !== 1) throw new Error(`the card drew ${heads.length} heads`);
  return heads[0] as HTMLElement;
}

for (const { assigns, listed, person, snoozes, state } of [
  { assigns: false, listed: true, person: "alice", snoozes: true, state: "open" },
  { assigns: true, listed: false, person: "", snoozes: false, state: "open" },
  { assigns: false, listed: false, person: "bob", snoozes: false, state: "open" },
  { assigns: false, listed: false, person: "", snoozes: false, state: "answered" },
] as const) {
  test(`the thread card of an ${state} ask ${person === "" ? "nobody has" : `${person} has`}, ${listed ? "which the reader's Inbox list holds" : "which the read Inbox list lacks"}, offers ${snoozes ? "Snooze" : "no Snooze"} and ${assigns ? "Assign to me" : "no Assign to me"} in its head`, async () => {
    const facts = { issue_key: "CORE-1", waiting_on: "human", waiting_on_person: person } as const;
    const ask = state === "open" ? openAsk(facts) : answeredAsk(facts);
    spy("getAsk", { ...askRead(ask), replies: [] });
    spy("getIssue", { closed_at: null } as unknown as IssueDetails);
    spy("getIssueSubscribers", { rows: [] });
    const client = renderCard(
      commentRow({ kind: "ask", ref: `/issues/CORE-1?ask=${ask.id}`, thread_id: ask.id })
    );
    act(() => client.setQueryData(inboxQuery().queryKey, listed ? [ask as InboxRow] : []));

    const head = within(await waitFor(() => threadCardHead(ask.id)));
    await head.findByRole("button", { name: /^More for CORE-1/u });
    expect(head.queryAllByLabelText(/^Snooze CORE-1: /u)).toHaveLength(snoozes ? 1 : 0);
    expect(head.queryAllByRole("button", { name: "Assign CORE-1 to me" })).toHaveLength(
      assigns ? 1 : 0
    );
  });
}

for (const outcome of ["holds the ask", "fails"] as const) {
  test(`the thread card of an open ask that waits on the reader offers no Snooze, held or ready, while its read of the Inbox list is pending, and ${outcome === "fails" ? "none once that read fails" : "Snooze once that read holds the ask"}`, async () => {
    const ask = openAsk({ issue_key: "CORE-1", waiting_on: "human", waiting_on_person: "alice" });
    spy("getAsk", { ...askRead(ask), replies: [] });
    spy("getIssue", { closed_at: null } as unknown as IssueDetails);
    spy("getIssueSubscribers", { rows: [] });
    const list = Promise.withResolvers<MyInboxRead>();
    const getMyInbox = spyOn(api, "getMyInbox").mockReturnValue(list.promise);
    restores.push(getMyInbox);
    const client = renderCard(
      commentRow({ kind: "ask", ref: `/issues/CORE-1?ask=${ask.id}`, thread_id: ask.id })
    );

    try {
      const head = within(await waitFor(() => threadCardHead(ask.id)));
      await head.findByRole("button", { name: /^More for CORE-1/u });
      expect(getMyInbox).toHaveBeenCalledTimes(1);
      expect(
        head
          .queryAllByRole("button", { name: /Snooze/u })
          .map((button) => button.getAttribute("aria-label") ?? button.textContent),
        "the Snooze controls the head draws"
      ).toEqual([]);
      await act(async () => {
        if (outcome === "fails") {
          list.reject(new ApiError(503, { code: "OVERLOADED", error: "unavailable" }));
        } else {
          list.resolve({
            answer: {
              counts: { asks_waiting: 1, by_type: {}, needs_you: 1, threads_unread: 0 },
              items: [{ ask, at: ask.created_at, kind: "ask", type: "question" }],
              total: 1,
            },
            asOf: ask.created_at,
          } as unknown as MyInboxRead);
        }
        await list.promise.catch(() => undefined);
      });
      await waitFor(() =>
        expect(client.getQueryState(inboxQuery().queryKey)?.status).toBe(
          outcome === "fails" ? "error" : "success"
        )
      );
      if (outcome === "fails") {
        expect(
          head
            .queryAllByRole("button", { name: /Snooze/u })
            .map((button) => button.getAttribute("aria-label") ?? button.textContent),
          "the Snooze controls the head draws"
        ).toEqual([]);
      } else {
        expect(await head.findAllByLabelText(/^Snooze CORE-1: /u)).toHaveLength(1);
      }
    } finally {
      list.reject(new Error("the test ended with the read still out"));
    }
  });
}

test("the thread card of an open approval request offers its Reviews, as the reading column's head does", async () => {
  const ask = openAsk({
    approval: {
      artifact_id: "spec-1",
      documents: [],
      name: "spec.md",
      requested_version: 1,
      version: 1,
    },
    issue_key: "CORE-1",
    kind: "approval",
  });
  spy("getAsk", { ...askRead(ask), replies: [] });
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getIssueSubscribers", { rows: [] });
  renderCard(commentRow({ kind: "ask", ref: `/issues/CORE-1?ask=${ask.id}`, thread_id: ask.id }));

  const head = await waitFor(() => threadCardHead(ask.id));
  await userEvent.setup().click(within(head).getByRole("button", { name: /^More/u }));
  expect(screen.getAllByRole("menuitem", { name: "Reviews" })).toHaveLength(1);
});

test("a comment thread's card and an agent message's card offer no Snooze and no Assign to me", async () => {
  serveCommentThread([comment("comment-1", "The retry budget"), comment("comment-2", "Agreed.")]);
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  renderCard(commentRow());
  await waitFor(() => threadCardHead());
  await screen.findByText("Agreed.");
  expect(
    threadCardHead().querySelectorAll("[data-inbox-snooze], [data-inbox-assign]")
  ).toHaveLength(0);
  cleanup();

  listed([session]);
  spy("listAgentComments", []);
  renderCard(plannerAgentRow());
  await waitFor(() => threadCardHead());
  expect(
    threadCardHead().querySelectorAll("[data-inbox-snooze], [data-inbox-assign]")
  ).toHaveLength(0);
});

test("an answered ask's Done card, which draws its thread as the ask card, draws one head band", async () => {
  const ask = answeredAsk({ issue_key: "CORE-1" });
  spy("getAsk", { ...askRead(ask), replies: [] });
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getIssueSubscribers", { rows: [] });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AnsweredCard
          answered={doneAnswered(
            [answerEntry({ ask_id: ask.id })],
            dismissedAskThread(ask.id, "2026-10-09T00:00:00Z")
          )}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  const card = await waitFor(() => {
    const drawn = document.querySelector<HTMLElement>("[data-done-card]");
    if (drawn?.querySelector(`[data-ask-card="${ask.id}"]`) == null) {
      throw new Error("the Done card drew no ask");
    }
    return drawn;
  });
  expect(card.querySelectorAll("[data-ask-card-head]")).toHaveLength(1);
});

test("a Done card whose later read fails keeps the ask it drew", async () => {
  const ask = answeredAsk({ issue_key: "CORE-1" });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({ ...askRead(ask), replies: [] });
  restores.push(getAsk);
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getIssueSubscribers", { rows: [] });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AnsweredCard
          answered={doneAnswered(
            [answerEntry({ ask_id: ask.id })],
            dismissedAskThread(ask.id, "2026-10-09T00:00:00Z")
          )}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const drawn = () => document.querySelector(`[data-done-card] [data-ask-card="${ask.id}"]`);
  await waitFor(() => expect(drawn()).not.toBeNull());
  getAsk.mockRejectedValue(new Error("the ask is unread"));
  await act(() => client.refetchQueries({ exact: true, queryKey: ["ask-thread", ask.id] }));
  expect(client.getQueryState(["ask-thread", ask.id])?.status).toBe("error");
  expect(drawn()).not.toBeNull();
});

const SETTLED = ["answered", "declined", "retracted", "withdrawn", "resolved"] as const;

function settledAsk(state: (typeof SETTLED)[number], urgency: "blocking" | "high"): Ask {
  return state === "answered"
    ? answeredAsk({ issue_key: "CORE-1", urgency })
    : answeredAsk({
        answer: null,
        issue_key: "CORE-1",
        resolution: {
          actor: { id: "session-1", kind: "session" },
          at: "2026-10-08T03:00:00Z",
          kind: state,
          reason: "Settled elsewhere.",
        },
        state: "resolved",
        urgency,
      });
}

for (const state of SETTLED) {
  for (const [urgency, word] of [
    ["high", "High"],
    ["blocking", "Blocking"],
  ] as const) {
    for (const surface of ["thread card", "Done card"] as const) {
      test(`a ${urgency} ${state} ask's ${surface} names no urgency in its one head, keeps it in the card's name, and draws no notch`, async () => {
        const ask = settledAsk(state, urgency);
        spy("getAsk", { ...askRead(ask), replies: [] });
        spy("getIssue", { closed_at: null } as unknown as IssueDetails);
        spy("getIssueSubscribers", { rows: [] });
        if (surface === "thread card") {
          renderCard(
            commentRow({ kind: "ask", ref: `/issues/CORE-1?ask=${ask.id}`, thread_id: ask.id })
          );
        } else {
          const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
          client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
          render(
            <MemoryRouter>
              <QueryClientProvider client={client}>
                <AnsweredCard
                  answered={doneAnswered(
                    [answerEntry({ ask_id: ask.id })],
                    dismissedAskThread(ask.id, "2026-10-09T00:00:00Z")
                  )}
                />
              </QueryClientProvider>
            </MemoryRouter>
          );
        }
        const frame = surface === "thread card" ? "[data-inbox-thread-card]" : "[data-done-card]";
        const card = await waitFor(() => {
          const drawn = document.querySelector<HTMLElement>(frame);
          if (drawn?.querySelector(`[data-ask-record="${ask.id}"]`) == null) {
            throw new Error(`the ${surface} drew no record`);
          }
          if (
            drawn.querySelector(
              "[data-ask-result-headline], [data-ask-card-head] [data-ask-state]"
            ) === null
          ) {
            throw new Error(`the ${surface} drew no settled record yet`);
          }
          return drawn;
        });
        const heads = card.querySelectorAll<HTMLElement>("[data-ask-card-head]");
        expect(heads).toHaveLength(1);
        expect(heads[0]?.querySelector("[data-ask-head-urgency]")).toBeNull();
        expect(card.querySelector(`[data-ask-card="${ask.id}"]`)?.getAttribute("aria-label")).toBe(
          `Urgency: ${word}`
        );
        expect(card.querySelectorAll("[data-ask-urgency-notch]")).toHaveLength(0);
      });
    }
  }
}

test("an inbox thread marks an edited message and reads a deleted one as deleted", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const onIssue = { issue_key: "CORE-1", target: null };
  const root = message("message-1", "Have a look at the build", {
    ...onIssue,
    edited_at: "2026-10-12T00:30:00Z",
  });
  serveCommentThread([
    movedMessage(root),
    movedMessage(
      message("reply-1", "", {
        ...onIssue,
        author: { id: "bob", kind: "user" },
        created_at: "2026-10-12T01:00:00Z",
        deleted_at: "2026-10-12T01:05:00Z",
        deleted_by: { id: "bob", kind: "user" },
        in_reply_to: "message-1",
      }),
      root
    ),
  ]);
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
  conversations([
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

test("a reply in an Inbox agent thread that begins with /btw goes as BTW to the mention the root was written with", async () => {
  const user = userEvent.setup();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "The retry budget is too small.", {
      addressed_to: "session:planner",
      moved: true,
      mentions: [
        { delivery: "steer", session_id: "planner", target: "session:planner" },
        {
          added_at: "2026-10-12T00:30:00Z",
          delivery: "steer",
          session_id: "later",
          target: "session:later",
        },
      ],
    }),
    comment("comment-2", "Agreed.", {
      author: { id: "planner", kind: "session" },
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  const createComment = spyOn(api, "createComment").mockReturnValue(new Promise(() => {}));
  restores.push(createComment);
  renderCard(commentRow());
  const thread = await screen.findByTestId("inbox-thread-comment");
  const field = await within(thread).findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
  expect(field.value, "the box wrote the root's mention in front of the words").toBe("");
  await user.click(field);
  await user.paste("/btw Ship it.");
  await user.click(within(thread).getByRole("button", { name: "Send" }));
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  expect(createComment.mock.calls[0]?.slice(0, 2)).toEqual([
    "CORE-1",
    {
      body: "Ship it.",
      delivery: "btw",
      mentions: [{ target: "session:planner" }],
      reply_to: "comment-1",
    },
  ]);
});

function deliveredTo(delivery: string, created_at: string): CommentDelivery {
  return {
    attempt: 1,
    comment_id: "comment-1",
    created_at,
    delivery,
    duplicate: false,
    envelope_id: "envelope-1",
    error: null,
    reply_id: null,
    resolve_error: null,
    session_id: "planner",
    state: "sent",
    target: "session:planner",
  } as CommentDelivery;
}

/** The newest delivery to the session, what the session takes, and the mode a plain reply goes in. */
const REPLY_MODES = [
  ["btw", ["aside", "btw", "steer"], "btw"],
  ["aside", ["aside", "btw", "steer"], "aside"],
  ["steer", ["aside", "btw", "steer"], "steer"],
  ["steer", ["aside", "btw"], "btw"],
  ["steer", ["aside"], "aside"],
] as const;

// If this test fails because it is brittle, delete it.
test.each(REPLY_MODES)(
  "a plain reply in an Inbox issue thread after a %s to a session taking %j goes as %s",
  async (last, capabilities, delivery) => {
    const user = userEvent.setup();
    listed([{ ...session, capabilities: [...capabilities] }]);
    spy("getIssue", { closed_at: null } as unknown as IssueDetails);
    serveCommentThread([
      comment("comment-1", "The retry budget is too small.", {
        deliveries: [deliveredTo("aside", "2026-10-12T00:00:00Z")],
        addressed_to: "session:planner",
        mentions: [{ delivery: "aside", session_id: "planner", target: "session:planner" }],
      }),
      comment("comment-2", "And the timeout.", {
        created_at: "2026-10-12T01:00:00Z",
        deliveries: [deliveredTo(last, "2026-10-12T01:00:00Z")],
        reply_to: "comment-1",
      }),
    ]);
    const createComment = spyOn(api, "createComment").mockReturnValue(new Promise(() => {}));
    restores.push(createComment);
    renderCard(commentRow());
    const thread = await screen.findByTestId("inbox-thread-comment");
    await user.click(await within(thread).findByRole("textbox", { name: "Reply" }));
    await user.paste("Ship it.");
    await user.click(within(thread).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.[1]).toEqual({
      body: "Ship it.",
      delivery,
      mentions: [{ target: "session:planner" }],
      reply_to: "comment-1",
    });
  }
);

// If this test fails because it is brittle, delete it.
test.each(REPLY_MODES)(
  "a plain reply in an Inbox Agent card after a %s to a session taking %j goes as %s",
  async (last, capabilities, delivery) => {
    const user = userEvent.setup();
    listed([{ ...session, capabilities: [...capabilities] }]);
    restores.push(
      spyOn(api, "listAgentComments").mockResolvedValue([
        {
          ...agentCommentRow({ message: message("message-1", "Have a look"), replies: [] }),
          deliveries: [deliveredTo(last, "2026-10-12T00:00:00Z")],
        },
      ])
    );
    const createDirectPost = spyOn(api, "createDirectPost").mockReturnValue(new Promise(() => {}));
    restores.push(createDirectPost);
    renderCard(plannerAgentRow());
    const body = await screen.findByTestId("inbox-thread-agent");
    await user.click(await within(body).findByRole("textbox", { name: "Comment" }));
    await user.paste("Ship it.");
    await user.click(within(body).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createDirectPost).toHaveBeenCalledTimes(1));
    expect(createDirectPost.mock.calls[0]?.slice(0, 2)).toEqual([
      "planner",
      { body: "Ship it.", delivery, reply_to: "message-1" },
    ]);
  }
);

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

interface HeldCommentRead {
  readonly reject: (reason: unknown) => void;
  readonly resolve: (read: CommentRead) => void;
}

function commentReadHeld(): HeldCommentRead {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const held = Promise.withResolvers<CommentRead>();
  restores.push(spyOn(api, "getComment").mockReturnValueOnce(held.promise));
  renderCard(
    commentRow({ root_author: { id: "alice", kind: "user" } }),
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  return held;
}

test("a comment thread whose read is out draws its reply box from its row, holds Send with the reason, and keeps the box, its words and the caret when the read lands", async () => {
  const user = userEvent.setup();
  const held = commentReadHeld();
  const thread = await screen.findByTestId("inbox-thread-comment");
  const box = within(thread).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
  act(() => box.focus());
  await user.keyboard("half a reply");
  expect(within(thread).getByText("Send waits until the thread loads.")).toBeVisible();
  expect(within(thread).getByRole("button", { name: "Send" })).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  await act(async () =>
    held.resolve({
      comment: comment("comment-1", "The retry budget is too small."),
      replies: [comment("comment-2", "Agreed.", { reply_to: "comment-1" })],
    } as unknown as CommentRead)
  );
  expect(await within(thread).findByText("Agreed.")).toBeVisible();
  expect(within(thread).getByRole("textbox", { name: "Reply" })).toBe(box);
  expect(document.activeElement).toBe(box);
  expect(box.value).toBe("half a reply");
  expect(within(thread).queryByText("Send waits until the thread loads.")).toBeNull();
});

for (const status of [403, 404]) {
  test(`a reply box drawn before its comment thread's read goes when the read is refused with ${status}, and gives the focus to the thread's first turn`, async () => {
    const user = userEvent.setup();
    const refused = commentReadHeld();
    const thread = await screen.findByTestId("inbox-thread-comment");
    const box = within(thread).getByRole("textbox", { name: "Reply" });
    act(() => box.focus());
    await user.keyboard("half a reply");
    await act(async () => refused.reject(new ApiError(status, {})));
    await within(thread).findByRole("alert");
    expect(within(thread).queryByRole("textbox", { name: "Reply" })).toBeNull();
    expect(document.activeElement).toBe(thread.querySelector("[data-inbox-thread-turn]"));
  });
}

test("a reader who left the reply box before its comment thread's read is refused keeps the focus where they went", async () => {
  const user = userEvent.setup();
  const refused = commentReadHeld();
  const thread = await screen.findByTestId("inbox-thread-comment");
  act(() => within(thread).getByRole("textbox", { name: "Reply" }).focus());
  await user.keyboard("half a reply");
  await user.tab({ shift: true });
  const went = document.activeElement;
  expect(went).not.toBe(document.body);
  expect(within(thread).getByRole("textbox", { name: "Reply" })).not.toBe(went);
  await act(async () => refused.reject(new ApiError(404, {})));
  await within(thread).findByRole("alert");
  expect(within(thread).queryByRole("textbox", { name: "Reply" })).toBeNull();
  expect(document.activeElement).toBe(went);
});

test("a reply box drawn before its comment thread's read stays with its words and the caret when the read fails otherwise, under the failure and its Retry", async () => {
  const user = userEvent.setup();
  const failed = commentReadHeld();
  const thread = await screen.findByTestId("inbox-thread-comment");
  const box = within(thread).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
  act(() => box.focus());
  await user.keyboard("half a reply");
  await act(async () => failed.reject(new ApiError(503, {})));
  const failure = await within(thread).findByRole("alert");
  expect(within(failure).getByRole("button", { name: "Retry" })).toBeVisible();
  expect(within(thread).getByRole("textbox", { name: "Reply" })).toBe(box);
  expect(document.activeElement).toBe(box);
  expect(box.value).toBe("half a reply");
  expect(within(thread).getByText("Send waits until the thread loads.")).toBeVisible();
  expect(failure.compareDocumentPosition(box) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
});

const SEND_WAITS = "Send waits until the thread loads.";

const EARLIER_READ = agentCommentRow({
  message: message("message-0", "An earlier word to the planner"),
  replies: [
    message("reply-0", "Noted.", {
      author: { id: "planner", kind: "session" },
      in_reply_to: "message-0",
    }),
  ],
});

const NEWER_READ = agentCommentRow({
  message: message("message-1", "Have a look at the build"),
  replies: [
    message("reply-1", "Looked at it.", {
      author: { id: "planner", kind: "session" },
      created_at: "2026-10-12T01:00:00Z",
      in_reply_to: "message-1",
    }),
  ],
});

interface HeldAgentList {
  readonly reject: (reason: unknown) => void;
  readonly resolve: (rows: AgentCommentRow[]) => void;
}

async function lettersOnWarmList(): Promise<{
  readonly body: HTMLElement;
  readonly box: HTMLTextAreaElement;
  readonly list: HeldAgentList;
}> {
  listed([session]);
  const list = Promise.withResolvers<AgentCommentRow[]>();
  restores.push(spyOn(api, "listAgentComments").mockReturnValue(list.promise));
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(agentCommentsQuery("planner").queryKey, [EARLIER_READ], { updatedAt: 1 });
  renderCard(plannerAgentRow(), client);
  const body = await screen.findByTestId("inbox-thread-agent");
  const box = await waitFor(() => {
    const found = body.querySelector<HTMLTextAreaElement>("[data-inbox-agent-composer] textarea");
    if (found === null) throw new Error("the conversation draws no reply box");
    return found;
  });
  act(() => box.focus());
  await userEvent.setup().keyboard("half a reply");
  return { body, box, list };
}

test("an agent conversation whose session's list is cached without it draws its reply box while the list is read again, and the box keeps its element, words and caret when the list brings it", async () => {
  const { body, box, list } = await lettersOnWarmList();
  expect(within(body).getByText(SEND_WAITS)).toBeVisible();
  await act(async () => list.resolve([EARLIER_READ, NEWER_READ]));
  await waitFor(() => expect(within(body).queryByText(SEND_WAITS)).toBeNull());
  expect(body.querySelector("[data-inbox-agent-composer] textarea")).toBe(box);
  expect(document.activeElement).toBe(box);
  expect(box.value).toBe("half a reply");
  expect(within(body).getByRole("button", { name: "Send" })).not.toHaveAttribute(
    "aria-disabled",
    "true"
  );
});

test("an agent conversation's reply box drawn on a cached list goes when the list comes back without the conversation, and gives the focus to the first turn", async () => {
  const { body, list } = await lettersOnWarmList();
  await act(async () => list.resolve([EARLIER_READ]));
  await waitFor(() =>
    expect(body.querySelector("[data-inbox-agent-composer] textarea")).toBeNull()
  );
  expect(document.activeElement).toBe(body.querySelector("[data-inbox-thread-turn]"));
});

test("an agent conversation's reply box drawn on a cached list goes when the list is refused with 403, and gives the focus to the first turn", async () => {
  const { body, list } = await lettersOnWarmList();
  await act(async () => list.reject(new ApiError(403, {})));
  await waitFor(() =>
    expect(body.querySelector("[data-inbox-agent-composer] textarea")).toBeNull()
  );
  expect(document.activeElement).toBe(body.querySelector("[data-inbox-thread-turn]"));
});

test("an agent conversation's reply box drawn on a cached list stays with its words and caret when the list read fails with 500, under the failure and its Retry", async () => {
  const { body, box, list } = await lettersOnWarmList();
  await act(async () => list.reject(new ApiError(500, {})));
  const failure = await within(body).findByRole("alert");
  expect(within(failure).getByRole("button", { name: "Retry" })).toBeVisible();
  expect(body.querySelector("[data-inbox-agent-composer] textarea")).toBe(box);
  expect(document.activeElement).toBe(box);
  expect(box.value).toBe("half a reply");
  expect(within(body).getByText(SEND_WAITS)).toBeVisible();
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
  conversations(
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
  const createDirectPost = spyOn(api, "createDirectPost")
    .mockRejectedValueOnce(
      new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused the message" })
    )
    .mockResolvedValue({} as never);
  restores.push(createDirectPost);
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
  await waitFor(() => expect(createDirectPost).toHaveBeenCalledTimes(2));
  expect(
    createDirectPost.mock.calls.map(([sessionId, input]) => [sessionId, input.reply_to])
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
  const listAgentComments = spyOn(api, "listAgentComments").mockResolvedValue(
    [
      { message: message("message-1", "Question one"), replies: [] },
      { message: message("message-2", "Question two"), replies: [] },
    ].map(agentCommentRow)
  );
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (input) => ({
    as_of: "2026-10-12T01:00:00Z",
    limit: 200,
    offset: 0,
    rows: input?.state === "inbox" ? served : [],
    total: input?.state === "inbox" ? served.length : 0,
  }));
  const sent = Promise.withResolvers<CommentWithTrees>();
  const createDirectPost = spyOn(api, "createDirectPost").mockReturnValue(sent.promise);
  restores.push(getInbox, listAgentComments, listMyReplies, createDirectPost);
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
    const box = await view.findByRole("textbox", { name: "Reply" });
    await user.click(box);
    await user.paste("Another thought");
    const send = view.getByRole("button", { name: "Send" });
    await user.click(send);
    await waitFor(() => expect(createDirectPost).toHaveBeenCalledTimes(1));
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
      sent.resolve(
        agentCommentRow({
          message: message("own-reply", "Another thought", { in_reply_to: "message-1" }),
          replies: [],
        })
      )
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
          JSON.stringify(agentCommentsQuery(session.session_id).queryKey)
      )
    ).toHaveLength(1);
    expect(createDirectPost).toHaveBeenCalledTimes(1);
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
  const list = spyOn(api, "listAgentComments").mockResolvedValue(
    thread([first]).map(agentCommentRow)
  );
  restores.push(list);
  const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValue(
    new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused the message" })
  );
  restores.push(createDirectPost);
  const client = renderCard(plannerAgentRow());
  const user = userEvent.setup();

  await user.click(await screen.findByRole("textbox", { name: "Comment" }));
  await user.paste("Reply to the first answer");
  await user.click(screen.getByRole("button", { name: "Send" }));
  await screen.findByText("Couldn't send — Dispatch refused the message");

  list.mockResolvedValue(
    thread([first, answer("reply-2", "And one more thing.", "2026-10-12T02:00:00Z")]).map(
      agentCommentRow
    )
  );
  await act(() => client.invalidateQueries());
  expect(
    await screen.findByText(
      "This message was written as a reply to an earlier message, and this box now replies to a newer one. Discard it to write a reply here."
    )
  ).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  expect(screen.getByRole("button", { name: "Discard draft" })).toBeTruthy();
  expect(createDirectPost).toHaveBeenCalledTimes(1);
});

test("a selection in an Agent card's turns offers Quote reply and q puts it in the composer", async () => {
  listed([session]);
  conversations([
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

for (const kind of ["comment", "message"] as const) {
  test(`an Inbox ${kind} item reads its own thread, not the issue's comments`, async () => {
    const root = comment("root-1", "Only this discussion.");
    const reply = comment("reply-1", "A reply in this discussion.", {
      created_at: "2026-10-12T01:00:00Z",
      reply_to: root.id,
    });
    spy("getIssue", { closed_at: null } as unknown as IssueDetails);
    const wide = spyOn(api, "listComments").mockResolvedValue([root, reply]);
    const thread = spyOn(api, "getComment").mockResolvedValue({ comment: root, replies: [reply] });
    restores.push(wide, thread);
    renderCard(commentRow({ kind, ref: `/issues/CORE-1?${kind}=root-1`, thread_id: root.id }));
    expect(await screen.findByText(reply.body)).toBeTruthy();
    expect(wide).not.toHaveBeenCalled();
    expect(thread.mock.calls[0]?.[0]).toBe(root.id);
  });
}

const LATE_REPLY = {
  body: "A reply nobody has seen.",
  created_at: "2026-10-12T01:00:00Z",
} as const;

const LATE_WRITE_READS = {
  answer: (late: boolean) => ({
    ...askRead(
      late
        ? answeredAsk({
            answer: { ...firstAnswer, at: LATE_REPLY.created_at, text: LATE_REPLY.body },
          })
        : openAsk()
    ),
    replies: [comment("early", "An earlier reply.", { created_at: "2026-10-12T00:05:00Z" })],
  }),
  ask: (late: boolean) => ({
    ...askRead(answeredAsk()),
    replies: late ? [comment("late", LATE_REPLY.body, LATE_REPLY)] : [],
  }),
  comment: (late: boolean) => ({
    comment: comment("comment-1", "The root."),
    replies: late ? [comment("late", LATE_REPLY.body, LATE_REPLY)] : [],
  }),
  message: (late: boolean) => ({
    comment: comment("message-1", "The root."),
    replies: late ? [comment("late", LATE_REPLY.body, LATE_REPLY)] : [],
  }),
} as const;

test.each([
  {
    id: "comment-1",
    kind: "comment",
    queryKey: commentQuery("comment-1").queryKey,
    read: "getComment",
    write: "comment",
  },
  {
    id: "message-1",
    kind: "message",
    queryKey: commentQuery("message-1").queryKey,
    read: "getComment",
    write: "message",
  },
  {
    id: "ask-1",
    kind: "ask",
    queryKey: askThreadQuery("ask-1").queryKey,
    read: "getAsk",
    write: "ask",
  },
  {
    id: "ask-1",
    kind: "ask",
    queryKey: askThreadQuery("ask-1").queryKey,
    read: "getAsk",
    write: "answer",
  },
] as const)(
  "an Inbox $kind thread whose row has a write that the page does not is marked read only once a read has brought the write ($write)",
  async ({ id, kind, queryKey, read, write }) => {
    spy("getIssue", { closed_at: null } as unknown as IssueDetails);
    spy("getIssueSubscribers", { rows: [] });
    const reads = spyOn(api, read as "getComment");
    const answer = (late: boolean) =>
      reads.mockResolvedValue(LATE_WRITE_READS[write](late) as unknown as CommentRead);
    const mark = answerThreadReads().mockResolvedValue(undefined);
    restores.push(reads, mark);
    const sight = installIntersectionObserver();
    const newest = (late = false) => {
      const turn = [...document.querySelectorAll("[data-inbox-thread-turn]")].at(-1);
      const reply = [...document.querySelectorAll("[data-reply]")].at(-1);
      const record = document.querySelector(`[data-ask-record="${id}"]`);
      const drawn =
        kind !== "ask"
          ? (turn?.parentElement ?? document.querySelector(`[data-inbox-thread="${id}"]`))
          : late && write === "answer"
            ? record
            : (reply ?? record);
      if (drawn == null) throw new Error("the thread is not on the page");
      return drawn;
    };
    answer(false);
    const rows = [replyRow(id)];
    answerRequests(
      http.get("/api/v1/me/replies", () =>
        Response.json({ as_of: LATE_REPLY.created_at, limit: 200, offset: 0, rows, total: 1 })
      )
    );
    const client = renderCard(commentRow({ kind, thread_id: id }));
    try {
      await waitFor(() => expect(newest()).toBeVisible());
      await onFakeClock(() => dwellOn(sight, newest()));
      expect(mark).not.toHaveBeenCalled();

      answer(true);
      await act(async () => client.invalidateQueries({ queryKey }));
      await screen.findByText(LATE_REPLY.body);
      await onFakeClock(() => dwellOn(sight, newest(true)));
      await waitFor(() => expect(mark).toHaveBeenCalledTimes(1));
      expect(mark.mock.calls[0]?.slice(0, 2)).toEqual([
        id,
        { read_through: LATE_REPLY.created_at },
      ]);
    } finally {
      sight.restore();
    }
  }
);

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

for (const kind of ["comment", "agent"] as const) {
  test(`a change of order keeps the ${kind} thread's reply box, its words and its undo`, async () => {
    const user = userEvent.setup();
    spy("getIssue", { closed_at: null } as unknown as IssueDetails);
    if (kind === "agent") {
      const root = message("message-1", "Which checks have you read?");
      listed([session]);
      conversations([
        {
          message: root,
          replies: [
            message("message-2", "Both hold.", {
              author: { id: "planner", kind: "session" },
              created_at: "2026-10-12T01:00:00Z",
              in_reply_to: root.id,
            }),
          ],
        } satisfies MessageRead,
      ]);
    } else {
      serveCommentThread([
        comment("comment-1", "The retry budget is too small."),
        comment("comment-2", "Agreed.", {
          created_at: "2026-10-12T01:00:00Z",
          reply_to: "comment-1",
        }),
      ]);
    }
    const row = kind === "agent" ? plannerAgentRow() : commentRow();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <OrderPicker />
          <ThreadRowCard thread={row} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const box = await screen.findByRole<HTMLTextAreaElement>("textbox");
    await user.click(box);
    await user.keyboard("Hold the lease");
    await user.click(screen.getByRole("button", { name: "Newest first" }));
    const after = screen.getByRole<HTMLTextAreaElement>("textbox");
    expect(after).toHaveValue("Hold the lease");
    expect(after).toBe(box);
    await user.click(after);
    await user.keyboard("{Control>}z{/Control}");
    expect(after).toHaveValue("");
  });
}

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
    "a comment thread that a message began",
    "this thread",
    "Reply",
    () => {
      spy("getIssue", { closed_at: null });
      const read = serveCommentThread([
        movedMessage(
          message("message-1", "Have a look at the build", { issue_key: "CORE-1", target: null })
        ),
      ]);
      answerIssueComments().mockResolvedValue(
        comment("own-reply", "Raise it to five.", { reply_to: "message-1" })
      );
      renderCard(
        commentRow({
          ref: "/issues/CORE-1?comment=message-1",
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
      spy("getIssue", { closed_at: null });
      const { ask, read: answered } = askWithReply();
      const read = spyOn(api, "getAsk").mockResolvedValue(answered);
      restores.push(read);
      spy("getIssueSubscribers", { rows: [] });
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
      const read = spyOn(api, "listAgentComments").mockResolvedValue([
        agentCommentRow({ message: message("message-1", "Have a look at the build"), replies: [] }),
      ]);
      restores.push(read);
      spy(
        "createDirectPost",
        movedMessage(message("own-reply", "Raise it to five.", { in_reply_to: "message-1" }))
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

const CHECK_IN = {
  id: "check-in-1",
  interval_hours: 4,
  mark: { kind: "", since: null },
  next_due_at: "2026-10-12T16:00:00Z",
  now: "2026-10-12T12:00:00Z",
  owner: "alice",
  prompt: "What is ready to ship?",
  session_id: "planner",
  session_title: "Planner",
  state: "active",
  thread_id: "comment-1",
} as const;

const REMINDER = {
  due_at: "2026-10-12T12:00:00Z",
  id: "77",
  recorded_at: "2026-10-12T12:00:05Z",
  session_id: "planner",
  session_title: "Planner",
  text: "What is ready to ship?",
  thread_id: "comment-1",
};

const SAID_ABOUT = {
  "check-in": { key: issueCheckInQuery("CORE-1").queryKey, read: "getIssueCheckIn" },
  reminders: {
    key: threadRemindersQuery("CORE-1", "comment-1").queryKey,
    read: "getIssueCheckInReminders",
  },
  thread: { key: commentQuery("comment-1").queryKey, read: "getComment" },
} as const;

test.each([
  ["check-in's line", "stays with the focus", "thread", "gets no answer"],
  ["check-in's line", "stays with the focus", "check-in", "gets no answer"],
  ["check-in's line", "stays with the focus", "reminders", "is refused"],
  ["check-in's line", "goes and hands the focus to the thread", "thread", "is refused"],
  ["check-in's line", "stays with the focus", "check-in", "is refused"],
  ["reminder's line", "stays with the focus", "reminders", "gets no answer"],
  ["reminder's line", "stays with the focus", "reminders", "is refused"],
  ["reminder's line", "stays with the focus", "check-in", "is refused"],
  ["reminder's line", "goes and hands the focus to the thread", "thread", "is refused"],
] as const)(
  "the %s in an open thread %s where a later read of the %s %s",
  async (line, outcome, reread, ending) => {
    spy("getIssue", { closed_at: null } as unknown as IssueDetails);
    spy("getIssueCheckIn", { check_in: CHECK_IN });
    spy("getIssueCheckInReminders", { reminders: [REMINDER] });
    serveCommentThread([comment("comment-1", "The retry budget is too small.")]);
    const client = renderCard(commentRow({ check_in: CHECK_IN } as Partial<MyReplyThreadRow>));
    await waitFor(() => expect(document.querySelector("[data-check-in-line]")).not.toBeNull());
    const control = await screen.findByRole("button", {
      name: line === "check-in's line" ? /^(Next check-in|Check-in due)/ : /^Check-in ·/,
    });
    act(() => control.focus());

    const { key, read } = SAID_ABOUT[reread];
    const failure = ending === "is refused" ? refusal() : noAnswer();
    restores.push(spyOn(api, read).mockRejectedValue(failure));
    await act(() => client.refetchQueries({ exact: true, queryKey: key }));
    await waitFor(() => expect(client.getQueryState(key)?.status).toBe("error"));

    if (outcome === "stays with the focus") {
      expect(control).toHaveFocus();
    } else {
      expect(control).not.toBeInTheDocument();
      expect(document.activeElement?.matches("[data-inbox-thread-card]")).toBe(true);
    }
    expect(screen.queryAllByText(/^Could not refresh this thread/)).toHaveLength(
      reread === "thread" && ending === "gets no answer" ? 1 : 0
    );
  }
);
