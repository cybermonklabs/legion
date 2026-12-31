import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import {
  inboxQuery,
  inboxThreadsQuery,
  myInboxCountQuery,
  myRepliesOwnerQuery,
  whoAmIQuery,
} from "../../api/queries";
import type {
  Agent,
  Comment,
  IssueDetails,
  Message,
  MyRepliesResponse,
  MyReplyRow,
} from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { agentMessagesQuery } from "../../api/queries";
import { answeredAsk, thread as askRead } from "./ask-card-fixture";
import { Inbox } from "./Inbox";
import { widenToReadingPane } from "./inbox-page-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
  window.localStorage.clear();
});

const AS_OF = "2026-10-12T04:00:00Z";

function set(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return { as_of: AS_OF, limit: 0, offset: 0, rows: [...rows], total: rows.length };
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
    issue_key: "CORE-1",
    reply_block: null,
    target: null,
    ...overrides,
  };
}

const planner: Agent = {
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

type Kind = "comment" | "message" | "agent" | "ask";

function setUp(kind: Kind) {
  restores.push(
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    spyOn(api, "getCredentialPending").mockResolvedValue({ pending: [] } as never),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([] as never),
    spyOn(api, "listAgents").mockResolvedValue([planner]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf([planner]))
  );
  const gates: PromiseWithResolvers<unknown>[] = [];
  const held = () => {
    const gate = Promise.withResolvers<unknown>();
    gates.push(gate);
    return gate.promise as never;
  };
  let row: MyReplyRow;
  let answer: unknown;
  if (kind === "comment") {
    row = replyRow("comment-1", { subject: "The retry budget" });
    answer = {
      comment: comment("comment-1", "The retry budget"),
      replies: [comment("comment-2", "Restart the spare first.", { reply_to: "comment-1" })],
    };
    restores.push(spyOn(api, "getComment").mockImplementation(held));
  } else if (kind === "message") {
    row = replyRow("message-1", {
      kind: "message",
      ref: "/issues/CORE-1?message=message-1",
      subject: "The retry budget",
    });
    answer = {
      message: message("message-1", "The retry budget"),
      replies: [message("message-2", "Restart the spare first.", { in_reply_to: "message-1" })],
    };
    restores.push(spyOn(api, "getMessage").mockImplementation(held));
  } else if (kind === "agent") {
    row = plannerAgentRow({ subject: "The retry budget" });
    answer = [
      {
        message: message("message-1", "The retry budget", {
          issue_key: null,
          target: "session:planner",
        }),
        replies: [
          message("reply-1", "Restart the spare first.", {
            author: { id: "planner", kind: "session" },
            created_at: "2026-10-12T01:00:00Z",
            in_reply_to: "message-1",
            issue_key: null,
          }),
        ],
      },
    ];
    restores.push(spyOn(api, "listAgentMessages").mockImplementation(held));
  } else {
    const ask = answeredAsk({ issue_key: "CORE-1", question: "The retry budget" });
    row = replyRow("ask-1", {
      kind: "ask",
      ref: "/issues/CORE-1?ask=ask-1",
      subject: "The retry budget",
    });
    answer = {
      ...askRead(ask),
      replies: [comment("reply-2", "Restart the spare first.", { ask_id: ask.id })],
    };
    restores.push(spyOn(api, "getAsk").mockImplementation(held));
  }
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(inboxQuery().queryKey, []);
  client.setQueryData(inboxThreadsQuery().queryKey, set([row]));
  client.setQueryData(myInboxCountQuery().queryKey, {
    asks_waiting: 0,
    by_type: {},
    needs_you: 1,
    threads_unread: 1,
  });
  client.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, set([row]));
  return {
    answer: (value?: unknown) => act(async () => gates.at(-1)?.resolve(value ?? answer)),
    first: answer,
    calls: () => gates.length,
    client,
    refuse: () => act(async () => gates.at(-1)?.reject(new Error("503 from the read"))),
  };
}

for (const kind of ["comment", "message", "agent", "ask"] as const) {
  test(`REVIEW: ${kind} — slow first read, failed, Retry by keyboard; subject kept; where does focus go`, async () => {
    const narrow = widenToReadingPane();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const read = setUp(kind);
    render(
      <MemoryRouter initialEntries={["/"]}>
        <QueryClientProvider client={read.client}>
          <KeymapProvider>
            <main>
              <Inbox pane />
            </main>
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const pane = await screen.findByTestId("inbox-pane");
      await waitFor(() => expect(read.calls()).toBeGreaterThan(0));
      const loading = within(pane).queryByRole("status", { name: /^Opening the/ });
      console.log(`REVIEW ${kind} slow: skeleton=${loading !== null} subjectShown=${pane.textContent?.includes("The retry budget")}`);
      await read.refuse();
      const failure = await within(pane).findByRole("alert");
      console.log(`REVIEW ${kind} failed: alert="${failure.textContent}" subjectShown=${pane.textContent?.includes("The retry budget")}`);
      expect(pane).toHaveTextContent("The retry budget");
      const retry = within(failure).getByRole("button", { name: "Retry" });
      act(() => retry.focus());
      const user = userEvent.setup();
      await user.keyboard("{Enter}");
      await waitFor(() => expect(read.calls()).toBe(2));
      await read.answer();
      expect(await within(pane).findByText("Restart the spare first.")).toBeVisible();
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      const active = document.activeElement;
      const where =
        active === null || active === document.body
          ? "body"
          : `${active.tagName} ${active.getAttribute("data-testid") ?? ""} ${active.getAttribute("aria-label") ?? ""} ${(active.textContent ?? "").slice(0, 40)}`;
      console.log(`REVIEW ${kind} after Retry landed, focus is on: ${where}; in pane: ${pane.contains(active)}`);
      expect(active === document.body).toBe(false);
    } finally {
      cleanup();
      stopFocusFixup();
      narrow();
    }
  });
}

const KEYS: Record<Kind, readonly unknown[]> = {
  agent: agentMessagesQuery("planner").queryKey,
  ask: ["ask-thread", "ask-1"],
  comment: ["comment", "comment-1"],
  message: ["issue-message", "CORE-1", "message-1"],
};

function withNewReply(kind: Kind, first: unknown): unknown {
  if (kind === "comment") {
    const read = first as { comment: Comment; replies: Comment[] };
    return {
      ...read,
      replies: [
        ...read.replies,
        comment("comment-9", "A reply that came in while you typed.", {
          created_at: "2026-10-12T03:00:00Z",
          reply_to: "comment-1",
        }),
      ],
    };
  }
  if (kind === "message") {
    const read = first as { message: Message; replies: Message[] };
    return {
      ...read,
      replies: [
        ...read.replies,
        message("message-9", "A reply that came in while you typed.", {
          created_at: "2026-10-12T03:00:00Z",
          in_reply_to: "message-1",
        }),
      ],
    };
  }
  if (kind === "agent") {
    const [read] = first as { message: Message; replies: Message[] }[];
    return [
      {
        ...read,
        replies: [
          ...(read?.replies ?? []),
          message("reply-9", "A reply that came in while you typed.", {
            author: { id: "planner", kind: "session" },
            created_at: "2026-10-12T03:00:00Z",
            in_reply_to: "message-1",
            issue_key: null,
          }),
        ],
      },
    ];
  }
  const read = first as { replies: Comment[] };
  return {
    ...read,
    replies: [
      ...read.replies,
      comment("reply-9", "A reply that came in while you typed.", {
        ask_id: "ask-1",
        created_at: "2026-10-12T03:00:00Z",
      }),
    ],
  };
}

for (const kind of ["comment", "message", "agent", "ask"] as const) {
  test(`REVIEW: ${kind} — words typed in the box survive a reply that arrives, then a refresh that fails`, async () => {
    const narrow = widenToReadingPane();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const read = setUp(kind);
    render(
      <MemoryRouter initialEntries={["/"]}>
        <QueryClientProvider client={read.client}>
          <KeymapProvider>
            <main>
              <Inbox pane />
            </main>
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const pane = await screen.findByTestId("inbox-pane");
      await waitFor(() => expect(read.calls()).toBeGreaterThan(0));
      await read.answer();
      expect(await within(pane).findByText("Restart the spare first.")).toBeVisible();
      const boxes = await within(pane).findAllByRole("textbox");
      console.log(`REVIEW ${kind} boxes:`, boxes.map((box) => box.getAttribute("aria-label") ?? box.tagName));
      const box = boxes.at(-1) as HTMLTextAreaElement;
      const user = userEvent.setup();
      await user.click(box);
      await user.keyboard("draft words");
      const typed = () => (box.value ?? box.textContent ?? "");
      expect(typed()).toBe("draft words");
      const before = read.calls();
      await act(async () => {
        void read.client.refetchQueries({ queryKey: KEYS[kind] });
      });
      await waitFor(() => expect(read.calls()).toBe(before + 1));
      await read.answer(withNewReply(kind, read.first));
      expect(await within(pane).findByText("A reply that came in while you typed.")).toBeVisible();
      const boxNow = within(pane).getAllByRole("textbox").at(-1) as HTMLTextAreaElement;
      console.log(`REVIEW ${kind} after reply: same box=${boxNow === box} value="${boxNow.value}" focused=${document.activeElement === boxNow}`);
      expect(boxNow.value).toBe("draft words");
      expect(document.activeElement).toBe(boxNow);
      await act(async () => {
        void read.client.refetchQueries({ queryKey: KEYS[kind] });
      });
      await waitFor(() => expect(read.calls()).toBe(before + 2));
      await read.refuse();
      await afterFrameAndTasks();
      const boxLast = within(pane).getAllByRole("textbox").at(-1) as HTMLTextAreaElement;
      console.log(`REVIEW ${kind} after failed refresh: value="${boxLast.value}" focused=${document.activeElement === boxLast} alert=${within(pane).queryByRole("alert")?.textContent ?? null} replyStillShown=${pane.textContent?.includes("A reply that came in while you typed.")}`);
      expect(boxLast.value).toBe("draft words");
      expect(pane).toHaveTextContent("A reply that came in while you typed.");
    } finally {
      cleanup();
      stopFocusFixup();
      narrow();
    }
  });
}

for (const kind of ["comment", "message", "agent", "ask"] as const) {
  test(`REVIEW drawer: ${kind} card — slow, failed, Retry; subject kept`, async () => {
    const stopFocusFixup = emulateChromiumFocusFixup();
    const read = setUp(kind);
    render(
      <MemoryRouter initialEntries={["/"]}>
        <QueryClientProvider client={read.client}>
          <KeymapProvider>
            <main>
              <Inbox pane={false} />
            </main>
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const card = await waitFor(() => {
        const found = document.querySelector<HTMLElement>("[data-inbox-thread-card]");
        if (found === null) throw new Error("no thread card");
        return found;
      });
      await waitFor(() => expect(read.calls()).toBeGreaterThan(0));
      const shown = () => {
        const copy = card.cloneNode(true) as HTMLElement;
        for (const hidden of copy.querySelectorAll(".sr-only")) hidden.remove();
        return (copy.textContent ?? "").split("The retry budget").length - 1;
      };
      const body = card.querySelector<HTMLElement>("[data-inbox-thread-body]");
      const bodyShown = () => {
        const copy = body?.cloneNode(true) as HTMLElement | undefined;
        for (const hidden of copy?.querySelectorAll(".sr-only") ?? []) hidden.remove();
        return (copy?.textContent ?? "").split("The retry budget").length - 1;
      };
      console.log(`REVIEW drawer ${kind} slow: skeleton=${within(card).queryByRole("status", { name: /^Opening the/ }) !== null} subject in card=${shown()} in body=${bodyShown()}`);
      await read.refuse();
      const failure = await within(card).findByRole("alert");
      console.log(`REVIEW drawer ${kind} failed: alert="${failure.textContent}" subject in card=${shown()} in body=${bodyShown()}`);
      await userEvent.setup().click(within(failure).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(read.calls()).toBe(2));
      await read.answer();
      expect(await within(card).findByText("Restart the spare first.")).toBeVisible();
      console.log(`REVIEW drawer ${kind} retried: alert=${within(card).queryByRole("alert")?.textContent ?? null} subject in card=${shown()} in body=${bodyShown()}`);
      expect(bodyShown()).toBeGreaterThan(0);
    } finally {
      cleanup();
      stopFocusFixup();
    }
  });
}
