import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import type { Comment, IssueDetails, MyReplyThreadRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ThreadBody } from "./ThreadBody";
import { landingTurnOf, TurnLanding, turnLanding } from "./turn-landing";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0)) mock.mockRestore();
  window.localStorage.clear();
});

function comment(id: string, body: string, overrides: Partial<Comment> = {}): Comment {
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    ask_id: null,
    author: { id: "planner", kind: "session" },
    body,
    broadcast_id: null,
    created_at: "2026-10-12T00:00:00Z",
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    direct_session_id: null,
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

const THREAD: MyReplyThreadRow = {
  issue: { key: "CORE-1", title: "Fix the thing" },
  kind: "comment",
  priority_from: null,
  read_through: "2026-10-12T02:00:00Z",
  ref: "/issues/CORE-1/comments/comment-1",
  reply: {
    author: { id: "alice", kind: "user" },
    created_at: "2026-10-12T01:00:00Z",
    first_line: "Agreed.",
    id: "comment-2",
    kind: "reply",
  },
  resolved_priority: null,
  subject: "Status: the plan is drafted.",
  thread_id: "comment-1",
  unread: false,
  unread_count: 0,
  version: 1,
};

function drawThread(landing: string | undefined): void {
  restores.push(
    spyOn(api, "getComment").mockResolvedValue({
      comment: comment("comment-1", "Status: the plan is drafted."),
      replies: [
        comment("comment-2", "Agreed.", {
          author: { id: "alice", kind: "user" },
          created_at: "2026-10-12T01:00:00Z",
          reply_to: "comment-1",
        }),
      ],
    } as never),
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails)
  );
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queries.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  render(
    <MemoryRouter>
      <QueryClientProvider client={queries}>
        <TurnLanding value={landing}>
          <ThreadBody thread={THREAD} />
        </TurnLanding>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function turnOf(id: string): HTMLElement {
  const turn = document.querySelector<HTMLElement>(`[data-inbox-thread-turn="${id}"]`);
  if (turn === null) throw new Error(`the thread draws no turn ${id}`);
  return turn;
}

test("the turn an address lands on takes the focus in its thread, and the other turns stay out of the focus order", async () => {
  drawThread("comment-2");
  await waitFor(() => turnOf("comment-1"));
  await waitFor(() =>
    expect(document.activeElement, "the landed turn took no focus").toBe(turnOf("comment-2"))
  );
  expect(turnOf("comment-1").hasAttribute("tabindex"), "a turn not landed on takes the focus").toBe(
    false
  );
});

test("with no landing the thread moves no focus to a turn", async () => {
  drawThread(undefined);
  await waitFor(() => turnOf("comment-2"));
  expect(document.activeElement?.closest("[data-inbox-thread-turn]") ?? null).toBeNull();
  expect(turnOf("comment-2").hasAttribute("tabindex")).toBe(false);
});

test("the address's state names the turn to land on, and other state names none", () => {
  expect(landingTurnOf(turnLanding("comment-2"))).toBe("comment-2");
  expect(landingTurnOf({ inboxDefaultPick: true })).toBeUndefined();
  expect(landingTurnOf(null)).toBeUndefined();
});
