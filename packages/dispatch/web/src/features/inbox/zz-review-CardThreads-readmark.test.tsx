import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock } from "../../__tests__/fake-clock";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { answerThreadReads } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import {
  inboxQuery,
  inboxThreadsQuery,
  myInboxCountQuery,
  myRepliesOwnerQuery,
  whoAmIQuery,
} from "../../api/queries";
import type {
  Comment,
  IssueDetails,
  Message,
  MyRepliesResponse,
  MyReplyRow,
} from "../../api/types";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answeredAsk, thread as askRead } from "./ask-card-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { replyRow } from "../threads/replies-fixture";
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

const READ_BEFORE = "2026-10-12T00:30:00Z";
const SHOWN = "2026-10-12T01:00:00Z";
const NEVER_SHOWN = "2026-10-12T03:00:00Z";
const AS_OF = "2026-10-12T04:00:00Z";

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

function rowAt(id: string, at: string, words: string, unreadCount: number): MyReplyRow {
  return replyRow("comment-1", {
    issue: { key: "CORE-1", title: "Fix the thing" },
    read_through: READ_BEFORE,
    reply: {
      author: { id: "bob", kind: "user" },
      created_at: at,
      first_line: words,
      id,
      kind: "reply",
    },
    subject: "The retry budget",
    unread: true,
    unread_count: unreadCount,
  });
}

function set(rows: readonly MyReplyRow[]): MyRepliesResponse {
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
  client.setQueryData(inboxThreadsQuery().queryKey, set(rows));
  client.setQueryData(myInboxCountQuery().queryKey, {
    asks_waiting: 0,
    by_type: {},
    needs_you: rows.length,
    threads_unread: rows.length,
  });
  client.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, set(rows));
  return client;
}

function turnWatch(id: string): Element {
  const turn = document.querySelector(`[data-inbox-thread-turn="${id}"]`);
  const watched = turn?.parentElement;
  if (watched === null || watched === undefined) throw new Error(`${id} is not drawn`);
  return watched;
}

const ROOT = comment("comment-1", "The retry budget is too small.");
const SEEN = comment("comment-2", "Agreed.", {
  author: { id: "bob", kind: "user" },
  created_at: SHOWN,
  reply_to: "comment-1",
});
const UNSEEN = comment("comment-3", "Wait, one more thing.", {
  author: { id: "bob", kind: "user" },
  created_at: NEVER_SHOWN,
  reply_to: "comment-1",
});

async function openWithNewerRowOnList(refresh: "fails" | "lands" | "held") {
  const narrow = widenToReadingPane();
  const viewport = installIntersectionObserver();
  const mark = answerThreadReads().mockResolvedValue(undefined);
  restores.push(
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    spyOn(api, "getCredentialPending").mockResolvedValue({ pending: [] } as never)
  );
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: ROOT,
    replies: [SEEN],
  } as never);
  restores.push(getComment);
  const first = rowAt("comment-2", SHOWN, "Agreed.", 1);
  const client = seeded([first]);
  render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <Inbox pane />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const pane = await screen.findByTestId("inbox-pane");
  await waitFor(() =>
    expect(pane.querySelector('[data-inbox-thread-turn="comment-2"]')).not.toBeNull()
  );

  if (refresh === "fails") {
    getComment.mockRejectedValue(new Error("503 from the comment read"));
  } else if (refresh === "held") {
    getComment.mockReturnValue(new Promise(() => undefined) as never);
  } else {
    getComment.mockResolvedValue({ comment: ROOT, replies: [SEEN, UNSEEN] } as never);
  }
  const newer = rowAt("comment-3", NEVER_SHOWN, "Wait, one more thing.", 2);
  await act(async () => {
    client.setQueryData(inboxThreadsQuery().queryKey, set([newer]));
    client.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, set([newer]));
    if (refresh === "held") void client.refetchQueries({ queryKey: ["comment", "comment-1"] });
    else await client.refetchQueries({ queryKey: ["comment", "comment-1"] });
  });
  return { client, mark, narrow, pane, viewport };
}

test("REVIEW: a comment thread whose refresh fails keeps its old turns, and a dwell on them marks the thread read through the list row's newer reply that was never drawn", async () => {
  const { mark, narrow, pane, viewport } = await openWithNewerRowOnList("fails");
  try {
    const drawnTurns = [...pane.querySelectorAll("[data-inbox-thread-turn]")].map((turn) =>
      turn.getAttribute("data-inbox-thread-turn")
    );
    console.log("REVIEW drawn turns after the failed refresh:", drawnTurns);
    console.log("REVIEW alert shown:", within(pane).queryByRole("alert")?.textContent ?? null);
    expect(pane.querySelector('[data-inbox-thread-turn="comment-3"]')).toBeNull();
    expect(pane).not.toHaveTextContent("Wait, one more thing.");
    await onFakeClock(() => dwellOn(viewport, turnWatch("comment-2")));
    console.log("REVIEW read marks sent:", JSON.stringify(mark.mock.calls.map((call) => call.slice(0, 2))));
    expect(mark.mock.calls.map((call) => call.slice(0, 2))).toEqual([
      ["comment-1", { read_through: NEVER_SHOWN }],
    ]);
  } finally {
    viewport.restore();
    cleanup();
    narrow();
  }
});

test("REVIEW control: when the refresh lands, the newer reply is drawn before the dwell marks it", async () => {
  const { mark, narrow, pane, viewport } = await openWithNewerRowOnList("lands");
  try {
    await waitFor(() =>
      expect(pane.querySelector('[data-inbox-thread-turn="comment-3"]')).not.toBeNull()
    );
    await onFakeClock(() => dwellOn(viewport, turnWatch("comment-3")));
    expect(mark.mock.calls.map((call) => call.slice(0, 2))).toEqual([
      ["comment-1", { read_through: NEVER_SHOWN }],
    ]);
  } finally {
    viewport.restore();
    cleanup();
    narrow();
  }
});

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

type Kind = "message" | "ask";

async function openKind(kind: Kind) {
  const narrow = widenToReadingPane();
  const viewport = installIntersectionObserver();
  const mark = answerThreadReads().mockResolvedValue(undefined);
  restores.push(
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    spyOn(api, "getCredentialPending").mockResolvedValue({ pending: [] } as never),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([] as never)
  );
  const id = kind === "message" ? "message-1" : "ask-1";
  const base = (at: string, replyId: string, count: number) =>
    replyRow(id, {
      issue: { key: "CORE-1", title: "Fix the thing" },
      kind,
      read_through: READ_BEFORE,
      ref: `/issues/CORE-1?${kind}=${id}`,
      reply: {
        author: { id: "bob", kind: "user" },
        created_at: at,
        first_line: "words",
        id: replyId,
        kind: "reply",
      },
      subject: kind === "ask" ? "Which release path?" : "The retry budget",
      unread: true,
      unread_count: count,
    });
  let read: ReturnType<typeof spyOn>;
  let key: readonly unknown[];
  if (kind === "message") {
    const root = message("message-1", "The retry budget is too small.");
    const seen = message("message-2", "Agreed.", {
      author: { id: "bob", kind: "user" },
      created_at: SHOWN,
      in_reply_to: "message-1",
    });
    read = spyOn(api, "getMessage").mockResolvedValue({ message: root, replies: [seen] } as never);
    key = ["issue-message", "CORE-1", "message-1"];
  } else {
    const ask = answeredAsk({ issue_key: "CORE-1" });
    const seen = comment("reply-2", "Agreed.", {
      ask_id: ask.id,
      author: { id: "bob", kind: "user" },
      created_at: SHOWN,
    });
    read = spyOn(api, "getAsk").mockResolvedValue({ ...askRead(ask), replies: [seen] } as never);
    key = ["ask-thread", "ask-1"];
  }
  restores.push(read);
  const first = base(SHOWN, kind === "message" ? "message-2" : "reply-2", 1);
  const client = seeded([first]);
  client.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, set([first]));
  render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <Inbox pane />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const pane = await screen.findByTestId("inbox-pane");
  await waitFor(() => expect(pane).toHaveTextContent("Agreed."));
  read.mockRejectedValue(new Error("503 from the thread read"));
  const newer = base(NEVER_SHOWN, kind === "message" ? "message-3" : "reply-3", 2);
  await act(async () => {
    client.setQueryData(inboxThreadsQuery().queryKey, set([newer]));
    client.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, set([newer]));
    await client.refetchQueries({ queryKey: key });
  });
  return { id, mark, narrow, pane, viewport };
}

for (const kind of ["message", "ask"] as const) {
  test(`REVIEW: a ${kind} thread whose refresh fails is marked read through the list row's newer reply`, async () => {
    const { id, mark, narrow, pane, viewport } = await openKind(kind);
    try {
      expect(pane).toHaveTextContent("Agreed.");
      console.log(`REVIEW ${kind} alert:`, within(pane).queryByRole("alert")?.textContent ?? null);
      const target =
        kind === "message"
          ? turnWatch("message-2")
          : pane.querySelector(`[data-inbox-thread="${id}"]`);
      if (target === null) throw new Error("no dwell target");
      await onFakeClock(() => dwellOn(viewport, target));
      console.log(
        `REVIEW ${kind} read marks:`,
        JSON.stringify(mark.mock.calls.map((call) => call.slice(0, 2)))
      );
      expect(mark.mock.calls.map((call) => call.slice(0, 2))).toEqual([
        [id, { read_through: NEVER_SHOWN }],
      ]);
    } finally {
      viewport.restore();
      cleanup();
      narrow();
    }
  });
}

test("REVIEW also-on-main check: while the refresh is still out, a dwell marks through the list row's newer reply", async () => {
  const { mark, narrow, pane, viewport } = await openWithNewerRowOnList("held");
  try {
    expect(pane.querySelector('[data-inbox-thread-turn="comment-3"]')).toBeNull();
    await onFakeClock(() => dwellOn(viewport, turnWatch("comment-2")));
    console.log("REVIEW held read marks:", JSON.stringify(mark.mock.calls.map((call) => call.slice(0, 2))));
    expect(mark.mock.calls.map((call) => call.slice(0, 2))).toEqual([
      ["comment-1", { read_through: NEVER_SHOWN }],
    ]);
  } finally {
    viewport.restore();
    cleanup();
    narrow();
  }
});

for (const order of ["oldest", "newest"] as const) {
  test(`REVIEW order ${order}: turns, fold, box, a new reply, and the dwell target`, async () => {
    window.localStorage.setItem(userPreferenceStorageKey("alice", "inbox.thread-order"), order);
    const narrow = widenToReadingPane();
    const viewport = installIntersectionObserver();
    const mark = answerThreadReads().mockResolvedValue(undefined);
    restores.push(
      spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
      spyOn(api, "getCredentialPending").mockResolvedValue({ pending: [] } as never)
    );
    const replies = [1, 2, 3, 4, 5].map((n) =>
      comment(`r-${n}`, `Reply number ${n}.`, {
        author: { id: "bob", kind: "user" },
        created_at: `2026-10-12T0${n}:00:00Z`,
        reply_to: "comment-1",
      })
    );
    const getComment = spyOn(api, "getComment").mockResolvedValue({
      comment: ROOT,
      replies,
    } as never);
    restores.push(getComment);
    const row = { ...rowAt("r-5", "2026-10-12T05:00:00Z", "Reply number 5.", 2), read_through: "2026-10-12T03:30:00Z" };
    const client = seeded([row]);
    render(
      <MemoryRouter initialEntries={["/"]}>
        <QueryClientProvider client={client}>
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
      await waitFor(() => expect(pane.querySelector('[data-inbox-thread-turn="r-5"]')).not.toBeNull());
      const sequence = () =>
        [...pane.querySelectorAll("[data-inbox-thread-turn], [aria-expanded], [data-held-foot] textarea, textarea")].map(
          (node) =>
            node.getAttribute("data-inbox-thread-turn") ??
            (node.hasAttribute("aria-expanded") ? `fold(${node.textContent})` : "box")
        );
      console.log(`REVIEW order ${order} drawn:`, JSON.stringify(sequence()));
      console.log(`REVIEW order ${order} box in held foot:`, document.querySelector("[data-held-foot] textarea") !== null);
      getComment.mockResolvedValue({
        comment: ROOT,
        replies: [
          ...replies,
          comment("r-6", "Reply number 6.", {
            author: { id: "bob", kind: "user" },
            created_at: "2026-10-12T06:00:00Z",
            reply_to: "comment-1",
          }),
        ],
      } as never);
      const newer = { ...rowAt("r-6", "2026-10-12T06:00:00Z", "Reply number 6.", 3), read_through: "2026-10-12T03:30:00Z" };
      await act(async () => {
        client.setQueryData(inboxThreadsQuery().queryKey, set([newer]));
        client.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, set([newer]));
        await client.refetchQueries({ queryKey: ["comment", "comment-1"] });
      });
      await waitFor(() => expect(pane.querySelector('[data-inbox-thread-turn="r-6"]')).not.toBeNull());
      console.log(`REVIEW order ${order} after r-6:`, JSON.stringify(sequence()));
      await onFakeClock(() => dwellOn(viewport, turnWatch("r-6")));
      console.log(`REVIEW order ${order} marks:`, JSON.stringify(mark.mock.calls.map((call) => call.slice(0, 2))));
    } finally {
      viewport.restore();
      cleanup();
      narrow();
    }
  });
}
