import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { holdFrames, nextFrame } from "../../__tests__/frames";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { statesOf } from "../../__tests__/registry-states";
import { test } from "../../__tests__/unmounting-test";
import { ApiError, api } from "../../api/client";
import { agentMessagesQuery, inboxThreadsQuery, issueQuery } from "../../api/queries";
import type {
  Agent,
  Comment,
  IssueDetails,
  Message,
  MessageDelivery,
  MessageRead,
  MyReplyRow,
  MyReplyThreadRow,
  ReferenceQuestions,
} from "../../api/types";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { heldNotice, nativeWriteNotice, notYetKnownText } from "../conversation/attempt-outcome";
import { thePageLeftItThere } from "../doc/readers-place";
import { MarkdownBody } from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  MarginReadTogether,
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
import { AskCard } from "./AskCard";
import { answeredAsk, thread as askRead } from "./ask-card-fixture";
import { renderInbox, rowIds, shortRow } from "./inbox-page-fixture";
import { ThreadBody } from "./ThreadBody";
import { ThreadRowCard } from "./ThreadRowCard";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** Every API mock a test installed, restored after it. */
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
  held_reason: null,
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
        <ThreadRowCard thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  render(tree);
  return client;
}

/** The reading column a thread is drawn in, and where its first unread message is drawn down
 *  it: happy-dom lays nothing out, computes no overflow and scrolls nothing, so what
 *  `whatScrolls` reads to find the box and the rectangles the placement measures are stated
 *  here (`features/doc/readers-place.ts`). */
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
    // The first unread message is drawn `UNREAD_BELOW` down the column, and so is each wrapper
    // the thread draws around it - one of which is what the placement measures.
    const holdsUnread = this.querySelector("[data-inbox-thread-first-unread]") !== null;
    const top = COLUMN_TOP + (holdsUnread ? UNREAD_BELOW : 0) - column.scrollTop;
    return { bottom: top + 100, height: 100, top } as DOMRect;
  });
  restores.push(rect);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  // The reads the Inbox already holds when it opens a thread in the reading pane: the body
  // draws its messages in the commit it mounts in, which is the commit whose effect places the
  // reader at the first unread one.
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

    // The thread opening where the reader left off is the page placing what it draws, written
    // through the one call that records it (`placeInView`, `features/doc/readers-place.ts`): it
    // measures what the browser's own `scrollIntoView({ block: "start" })` would do and then
    // writes it through the recorded call, so a landing correction watching the same column
    // goes on watching (`refocus-when-settled.ts`).
    await waitFor(() => expect(column.scrollTop).toBe(UNREAD_BELOW));
    expect(thePageLeftItThere(column)).toBe(true);

    // The reader scrolls the column themselves, and the correction stops.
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
  // Every message is drawn whole, by the one markdown renderer, which warms asynchronously.
  await waitFor(() => expect(body.textContent).toContain("Have a look at the build"));
  expect(body.textContent).toContain("Looked at it.");
  // The row names the unread reply, so only that message is marked New.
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

function readReplyAcceptedAsTurn(withdrawnAt?: string): void {
  listed([session]);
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
              envelope_id: "envelope-1",
              error: null,
              message_id: "reply-1",
              reply_id: null,
              session_id: "planner",
              state: "sent",
              ...(withdrawnAt === undefined ? {} : { withdrawn_at: withdrawnAt }),
            },
          ],
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));
}

test("a reply the session took as a user turn says so and links the live view", async () => {
  readReplyAcceptedAsTurn();

  const note = await screen.findByTestId("agent-reply-accepted");
  expect(note.textContent).toBe("Taken as a turn of the live conversation.");
  const live = screen.getByRole("link", { name: "Live view" });
  expect(live.getAttribute("href")).toBe("/agents/planner/live");
  expect(screen.queryByText(/Not delivered:/)).toBeNull();
});

for (const [receipt, earlierWritten] of [
  ["pending", false],
  ["unconfirmed", false],
  ["written", false],
  ["pending", true],
  ["unconfirmed", true],
] as const) {
  test(`Inbox shows a native ${receipt} outcome without inventing a transcript write${earlierWritten ? " despite an earlier written attempt" : ""}`, async () => {
    const latest: MessageDelivery = {
      accepted_as: "user_turn",
      accepted_at: "2026-10-12T01:00:05Z",
      attempt: earlierWritten ? 2 : 1,
      created_at: "2026-10-12T01:00:01Z",
      delivery: "steer",
      duplicate: false,
      envelope_id: "envelope-1",
      error: receipt === "unconfirmed" ? "not confirmed" : null,
      held_at: null,
      held_reason: null,
      message_id: "message-1",
      reply_id: null,
      requested_by: null,
      session_id: "planner",
      state: receipt === "unconfirmed" ? "failed" : "sent",
      write_receipt: receipt,
      ...(receipt === "unconfirmed" ? { write_receipt_expired_at: "2026-10-12T02:00:05Z" } : {}),
    };
    const { write_receipt_expired_at: _expiredAt, ...unexpired } = latest;
    listed([session]);
    spy("listAgentMessages", [
      {
        message: message("message-1", "Have a look at the build", {
          deliveries: [
            ...(earlierWritten
              ? [
                  {
                    ...unexpired,
                    attempt: 1,
                    state: "sent",
                    error: null,
                    write_receipt: "written",
                  } as const,
                ]
              : []),
            latest,
          ],
        }),
        replies: [],
      } satisfies MessageRead,
    ]);
    renderCard(plannerAgentRow({ unread_reply_ids: [] }));
    const body = await screen.findByTestId("inbox-thread-agent");
    if (receipt === "written") {
      expect(await within(body).findByTestId("agent-reply-accepted")).toBeInTheDocument();
    } else {
      await within(body).findByText(
        receipt === "pending" ? /Waiting for the session to confirm/ : /Not delivered:/
      );
      expect(within(body).queryByTestId("agent-reply-accepted")).toBeNull();
    }
    if (receipt === "unconfirmed") {
      expect(body).toHaveTextContent(/may still arrive if the session resumes/);
      expect(body).not.toHaveTextContent(/session answered with an error/i);
      expect(body.querySelector("[data-inbox-agent-composer]")).not.toBeNull();
    }
  });
}

// A Send the session answered that it cannot tell yet whether it arrived reads as the live view
// reads it (`attemptLines`): the waiting line and the not-yet-known words, or, for the undecided
// input, its held line in the waiting line's place. An older plugin's acceptance, with no write
// receipt, reads the same, never "Taken as a turn" (the row above). Control: a thread that draws
// no status for the not-yet-known outcome shows neither.
for (const receipt of ["pending", "legacy"] as const) {
  for (const held of [false, true]) {
    test(`Inbox shows a Send the session cannot tell about yet as not yet known${receipt === "legacy" ? ", after an older plugin's acceptance" : ""}${held ? ", with the undecided input's held line" : ""}`, async () => {
      listed([session]);
      spy("listAgentMessages", [
        {
          message: message("message-1", "Have a look at the build", {
            deliveries: [
              {
                ...messageDeliveryFields(),
                accepted_as: "user_turn",
                accepted_at: "2026-10-12T01:00:05Z",
                attempt: 1,
                created_at: "2026-10-12T01:00:01Z",
                delivery: "steer",
                envelope_id: "envelope-1",
                error: null,
                message_id: "message-1",
                reply_id: null,
                reply_reason: "transcript_unread",
                session_id: "planner",
                state: "sent",
                ...(receipt === "pending" ? { write_receipt: "pending" as const } : {}),
                ...(held
                  ? { held_at: "2026-10-12T01:00:06Z", held_reason: "undecided_input" as const }
                  : {}),
              },
            ],
          }),
          replies: [],
        } satisfies MessageRead,
      ]);
      renderCard(plannerAgentRow({ unread_reply_ids: [] }));
      const body = await screen.findByTestId("inbox-thread-agent");
      expect(await within(body).findByText(notYetKnownText)).toBeInTheDocument();
      const waiting = nativeWriteNotice("pending") ?? "";
      if (held) {
        expect(within(body).getByText(heldNotice("undecided_input") ?? "")).toBeInTheDocument();
        expect(within(body).queryByText(waiting)).toBeNull();
      } else {
        expect(within(body).getByText(waiting)).toBeInTheDocument();
      }
      expect(within(body).queryByText(/^Failed:/)).toBeNull();
      expect(within(body).queryByTestId("agent-reply-accepted")).toBeNull();
    });
  }
}

// The session's cannot-tell reply replaced its own moved-Send reply: the attempt names no reply
// and holds the cannot-tell reason, and the moved reply stays a message of the conversation. The
// thread reads the cannot-tell words in that reply's place and draws no moved reply. Control: the
// moved reply that is still the attempt's reply is drawn, and no cannot-tell words.
for (const replaced of [true, false]) {
  test(`Inbox ${replaced ? "draws the cannot-tell reply in place of the session's replaced moved-Send reply" : "draws the session's moved-Send reply that still answers the Send"}`, async () => {
    listed([session]);
    spy("listAgentMessages", [
      {
        message: message("message-1", "Have a look at the build", {
          deliveries: [
            {
              ...messageDeliveryFields(),
              accepted_as: "user_turn",
              accepted_at: "2026-10-12T01:00:05Z",
              attempt: 1,
              created_at: "2026-10-12T01:00:01Z",
              delivery: "steer",
              envelope_id: "envelope-1",
              error: null,
              message_id: "message-1",
              reply_id: replaced ? null : "message-2",
              ...(replaced ? { reply_reason: "transcript_unread" as const } : {}),
              session_id: "planner",
              state: "sent",
            },
          ],
        }),
        replies: [
          message("message-2", MOVED_ACCEPTED_SEND_REPLY, {
            author: { id: "planner", kind: "session" },
            created_at: "2026-10-12T01:00:06Z",
            in_reply_to: "message-1",
          }),
        ],
      } satisfies MessageRead,
    ]);
    renderCard(plannerAgentRow({ unread_reply_ids: [] }));
    const body = await screen.findByTestId("inbox-thread-agent");
    if (replaced) {
      expect(await within(body).findByText(notYetKnownText)).toBeInTheDocument();
      expect(within(body).queryByText(MOVED_ACCEPTED_SEND_REPLY)).toBeNull();
    } else {
      expect(await within(body).findByText(MOVED_ACCEPTED_SEND_REPLY)).toBeInTheDocument();
      expect(within(body).queryByText(notYetKnownText)).toBeNull();
    }
  });
}

// A take whose transcript record is missing reads in the thread as the live view reads it: the
// session's report of the take, never "Taken as a turn" or the waiting line. Control: a thread
// that draws no status for a taken outcome shows none of its words.
test("Inbox shows a take whose transcript record is not saved yet in the session's words", async () => {
  listed([session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build", {
        deliveries: [
          {
            ...messageDeliveryFields(),
            accepted_as: "user_turn",
            accepted_at: "2026-10-12T01:00:05Z",
            attempt: 1,
            created_at: "2026-10-12T01:00:01Z",
            delivery: "steer",
            envelope_id: "envelope-1",
            error: null,
            message_id: "message-1",
            reply_id: null,
            session_id: "planner",
            state: "sent",
            taken: { reason: "row_unsaved" },
            write_receipt: "taken",
          },
        ],
      }),
      replies: [],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  const body = await screen.findByTestId("inbox-thread-agent");
  expect(
    await within(body).findByText(
      "Taken by the session; its transcript record is not saved yet. It was not sent again."
    )
  ).toBeInTheDocument();
  expect(within(body).queryByText(nativeWriteNotice("pending") ?? "")).toBeNull();
  expect(within(body).queryByTestId("agent-reply-accepted")).toBeNull();
});

test("Inbox shows a failed no-envelope pending receipt instead of Waiting and keeps the new-message composer", async () => {
  const error = "The session did not answer the listener.";
  listed([session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build", {
        deliveries: [
          {
            ...messageDeliveryFields(),
            accepted_as: "user_turn",
            attempt: 1,
            created_at: "2026-10-12T01:00:01Z",
            delivery: "steer",
            envelope_id: null,
            error,
            message_id: "message-1",
            reply_id: null,
            session_id: "planner",
            state: "failed",
            write_receipt: "pending",
          },
        ],
      }),
      replies: [],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  const body = await screen.findByTestId("inbox-thread-agent");
  expect(await within(body).findByText(/^Failed:/)).toHaveTextContent(error);
  expect(within(body).queryByText(/Waiting for|Delivered to/)).toBeNull();
  expect(within(body).queryByTestId("agent-reply-accepted")).toBeNull();
  expect(body.querySelector("[data-inbox-agent-composer]")).not.toBeNull();
});

// Dispatch reads a message with every attempt it has. A message to a role reaches whichever
// session holds the role, so once the role passes from the planner to the reviewer, a Retry adds
// an attempt that names the reviewer. Each session's Agent row reads its own latest attempt.
for (const reader of ["planner", "reviewer"] as const) {
  test(`the ${reader}'s Agent row reads its own attempt of a role's message the reviewer took over`, async () => {
    const error = "no live session reviewer";
    const attempt = {
      ...messageDeliveryFields(),
      delivery: "steer",
      message_id: "message-1",
      reply_id: null,
    } as const;
    listed([session, { ...session, session_id: "reviewer", title: "Reviewer" }]);
    spy("listAgentMessages", [
      {
        message: message("message-1", "Have a look at the build", {
          deliveries: [
            {
              ...attempt,
              attempt: 1,
              created_at: "2026-10-12T01:00:01Z",
              envelope_id: "envelope-1",
              error: null,
              session_id: "planner",
              state: "sent",
            },
            {
              ...attempt,
              attempt: 2,
              created_at: "2026-10-12T01:05:01Z",
              envelope_id: null,
              error,
              session_id: "reviewer",
              state: "failed",
            },
          ],
          target: "role:planner",
        }),
        replies: [],
      } satisfies MessageRead,
    ]);
    renderCard(
      reader === "planner"
        ? plannerAgentRow({ unread_reply_ids: [] })
        : agentRow("message-1", {
            ref: "/agents/reviewer/live",
            session: { id: "reviewer", name: "Reviewer" },
            subject: "Have a look at the build",
            unread_reply_ids: [],
          })
    );
    const body = await screen.findByTestId("inbox-thread-agent");
    await waitFor(() => expect(body.textContent).toContain("Have a look at the build"));
    if (reader === "planner") {
      expect(body).not.toHaveTextContent(error);
      expect(within(body).queryByText(/^Failed:/)).toBeNull();
    } else {
      expect(within(body).getByText(/^Failed:/)).toHaveTextContent(error);
    }
  });
}

// An attempt of a role's message that the listener kept for the role recorded no session, so its
// line names the role's address, not the session whose Agent row draws it; the session's own
// later attempt still heads the status.
test("an Agent row names the role for an earlier attempt kept for it, not its own session", async () => {
  const error = "no live session planner";
  const attempt = {
    ...messageDeliveryFields(),
    delivery: "steer",
    message_id: "message-1",
    reply_id: null,
  } as const;
  listed([session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build", {
        deliveries: [
          {
            ...attempt,
            attempt: 1,
            created_at: "2026-10-12T01:00:01Z",
            envelope_id: "envelope-1",
            error: null,
            session_id: "",
            state: "queued",
          },
          {
            ...attempt,
            attempt: 2,
            created_at: "2026-10-12T01:05:01Z",
            envelope_id: null,
            error,
            session_id: "planner",
            state: "failed",
          },
        ],
        target: "role:planner",
      }),
      replies: [],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  const body = await screen.findByTestId("inbox-thread-agent");
  expect(await within(body).findByText(/^Failed:/)).toHaveTextContent(error);
  expect(
    within(body).getByText(
      /^Attempt 1: Kept for role:planner: the role's next session gets it if one takes the role within one hour$/
    )
  ).toBeTruthy();
});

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

test("a session the live list no longer holds says so and offers no composer", async () => {
  // The reply is read as soon as the ended note shows, and only a loaded engine has drawn it by
  // then (`MarkdownBody`): the first body of a file takes the asynchronous path.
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
  // The thread is still there to read, whatever became of the session.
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

// A list that holds only capabilities that are no delivery mode takes no message either, and the
// warning says that is why, not that the plugin cannot reach the conversation.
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
  // The thread is read in the commit that mounts its card, which only a loaded engine draws
  // (`MarkdownBody`): the first body of a file takes the asynchronous path.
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
  // Written after the row's read mark, so only the reply is new.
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
  const href = "https://github.com/acme/focus/blob/main/guide.ts#L1";
  const snippet = spyOn(api, "getGitHubSnippet").mockResolvedValue({
    metadata: { deadline: Date.now() + 60_000, repositoryId: "32" },
    snippet: {
      commit: "0123456789abcdef0123456789abcdef01234567",
      lines: ["const afterFocus = true;"],
      path: "guide.ts",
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
    serveCommentThread([data.comment, ...data.replies]);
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
    const view = render(draw(false));
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
    const text = await screen.findByText("Earlier says #rollout.");
    const card = viewport.observed().find((element) => element.contains(text));
    if (card === undefined) throw new Error("the earlier reply is not watched");
    await act(async () => {
      view.rerender(draw(true));
      viewport.show(card);
      await nextFrame();
      await nextFrame();
    });
    const reply = "/api/v1/references/questions?id=comment-1-earlier&kind=comment";
    const paths = batched.mock.calls.map(([reads]) => [...reads].sort());
    expect(paths).toEqual([["/api/v1/comments/margin", reply]]);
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

/** What each turn of `body`'s thread reads in its head: the author, what the thread is on, and
 *  the time, on one line. */
function turnHeads(body: HTMLElement): string[] {
  return [...body.querySelectorAll("[data-inbox-thread-turn]")].map(
    (turn) => turn.querySelector("p > span")?.textContent ?? ""
  );
}

// A session's title can start with another issue's key, so each turn names the issue its thread
// is on, as a link named by the issue's key and then its title, which shows its title on hover.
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

/** The answered ask on CORE-1 an Inbox thread is on, with bob's reply in its thread. */
function askWithReply() {
  const ask = answeredAsk({ issue_key: "CORE-1" });
  const reply = comment("reply-1", "Shipping it tonight.", {
    ask_id: ask.id,
    author: { id: "bob", kind: "user" },
    created_at: "2026-10-12T01:00:00Z",
  });
  return { ask, read: { ...askRead(ask), replies: [reply] } };
}

/** The head of the one reply `container`'s ask thread draws: its last line, under the body. */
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

// Only the Inbox's thread body says what the thread is on: the issue page, the margin and every
// other surface draw the same card with the reply's head as it was.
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

// Only a message on an issue takes an edit or a delete (409 NOT_AN_ISSUE_MESSAGE), so the thread
// is an issue's message conversation: an Agent thread's messages are on no issue.
test("an inbox thread marks an edited message and reads a deleted one as deleted", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const onIssue = { issue_key: "CORE-1", target: null };
  spy("listIssueMessages", [
    {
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
    } satisfies MessageRead,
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

// A thread box in the Inbox stands for its thread: its reply is the box's own address, which
// nothing ends, so it draws no Cancel reply. Pressed, that control would do nothing and leave the
// draft in the field (MentionComposer's `standing`).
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

// A root its author deleted takes no reply (409 POST_DELETED), so the Inbox thread draws no box
// under it, as the margin's card draws no reply composer there, and offers no Send. A reply the
// reader typed in the box before the delete is not lost: it is drawn as the reader's own words,
// saying the comment was deleted and giving no word of it, with Discard my draft, which drops it.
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

/** A card for each of `threads`, as the Inbox lists them below 1280 px; the setter draws the list
 *  again with the threads it is handed, over the same client. */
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

/** The card drawing thread `id`. */
function cardOf(id: string): HTMLElement {
  const found = document
    .querySelector(`[data-inbox-thread="${id}"]`)
    ?.closest<HTMLElement>("[data-inbox-thread-card]");
  if (found === null || found === undefined) throw new Error(`no card for ${id}`);
  return found;
}

// Two cards can be two threads of one session, each with a reply box of its own. A reply Dispatch
// refused in one is that thread's: a card for the other thread mounts with none of it - no draft,
// no refusal, no pending turn, no Retry that would send it as a reply there - and the refused
// card's Retry replies under its own thread's newest message.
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

// Dispatch keeps an Agent row in the Inbox after the person's own reply under it, and marks its
// replies read: the reads around the reply list the row, the write's own read listing it read. The
// row stays in the list, drawn read, and the reading view stays on it, while the write refreshes
// its conversation and the Replies once.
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
    // A live read while the reply is out still lists the row.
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

    await waitFor(() => expect(inboxThreadReads()).toBe(3)); // The write's own read.
    await waitFor(() => expect(box).toHaveValue(""));
    expect(readingRow()).toBe("agent:message-1");
    expect(screen.queryByText("This item left your Inbox.")).not.toBeInTheDocument();
    expect(rowIds()).toEqual(["agent:message-1", "agent:message-2"]);
    expect(shortRow("agent:message-1").querySelector('[aria-label="Unread"]')).toBeNull();
    expect(getInbox).toHaveBeenCalledTimes(1);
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

// An Agent card's box replies under its thread's newest message, which no press of the reader's
// moves. A message that comes while the box holds a refused reply moves the box onto it, so the
// refusal has no Retry there, and the box says what it can do: Discard, to write a reply to the
// newer message - never "reply to that message again", which it offers no way to do.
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

test("the last Inbox observer leaving a pending comment thread aborts its read", async () => {
  const started = Promise.withResolvers<AbortSignal | undefined>();
  const pending = Promise.withResolvers<{ comment: Comment; replies: Comment[] }>();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  restores.push(
    spyOn(api, "getComment").mockImplementation((_id, _press, signal) => {
      started.resolve(signal);
      return pending.promise;
    })
  );
  try {
    const client = renderCard(commentRow());
    const second = new QueryObserver(client, {
      queryKey: ["comment", "comment-1"],
      queryFn: ({ signal }) => api.getComment("comment-1", undefined, signal),
    });
    const stop = second.subscribe(() => {});
    let signal: AbortSignal | undefined;
    try {
      await act(async () => {
        signal = await started.promise;
      });
      expect(signal).toBeInstanceOf(AbortSignal);
      cleanup();
      expect(signal?.aborted).toBe(false);
    } finally {
      stop();
    }
    expect(signal?.aborted).toBe(true);
  } finally {
    await act(async () =>
      pending.resolve({ comment: comment("comment-1", "Question"), replies: [] })
    );
  }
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

// The reading pane's thread opens at its first unread reply under Oldest first. An order picked
// while it is open reorders it where it stands: the pick back to Oldest first does not scroll to
// that reply again.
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
  // The thread's open is written through `placeInView` (`features/doc/readers-place.ts`), which
  // measures the column and moves it rather than calling `scrollIntoView`. So the column is laid
  // out with its first unread turn `UNREAD_BELOW` down it, and where the column stands says
  // where the page put the reader.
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
              // Read through the second reply, so the third and the fourth are unread.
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

    // Oldest first when it opened: the two read replies folded, and the first unread one brought
    // to the column's top.
    await waitFor(() => expect(turns()).toEqual(["comment-1", "comment-4", "comment-5"]));
    await waitFor(() => expect(column.scrollTop).toBe(UNREAD_BELOW));
    expect(
      body.querySelector("[data-inbox-thread-first-unread]")?.getAttribute("data-inbox-thread-turn")
    ).toBe("comment-4");

    // The reader scrolls back up to the thread's root, and then picks an order twice.
    column.scrollTop = 0;
    await user.click(screen.getByRole("button", { name: "Newest first" }));
    expect(turns()).toEqual(["comment-1", "comment-5", "comment-4"]);
    await user.click(screen.getByRole("button", { name: "Oldest first" }));
    expect(turns()).toEqual(["comment-1", "comment-4", "comment-5"]);
    // Both orders came after the thread opened, and neither scrolled it: the column stands where
    // the reader left it.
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
