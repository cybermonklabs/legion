import { expect, spyOn, test } from "bun:test";

import type { CredentialPendingRow, InboxRow } from "@legion/contracts";
import { blockedOnYouText, needsYou } from "./BlockedOnYou";
import { withWaitingOnPerson } from "./inbox-fixture";

function request(record_id: string, requested_at: string): CredentialPendingRow {
  return {
    dispatch_scopes: null,
    identifiers: ["DEMO_API_KEY"],
    kind: "agent_secret",
    reason: "",
    record_id,
    requested_at,
    session: { enrollment: null, request: null },
  };
}

function ask(id: string, overrides: Partial<InboxRow> = {}): InboxRow {
  const row: InboxRow = {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-09-11T00:00:00Z",
    edited_at: null,
    id,
    issue: { assignee: "alice", key: "CORE-1", title: "Fix the thing" },
    issue_key: "CORE-1",
    kind: "question",
    last_reply: null,
    multiple: false,
    opened_event_id: 1,
    options: [],
    thread: {
      answers: [],
      claimant: null,
      edits: [],
      followers: [],
      replies: [],
      route: null,
      route_status: null,
      route_holder: null,
      route_status_reason: null,
    },
    priority: null,
    priority_from: null,
    resolved_priority: null,
    snoozed_until: null,
    question: "Which approach?",
    state: "open",
    waiting_on: "human",
    urgency: "med",
    ...overrides,
  };
  return withWaitingOnPerson(row);
}

test("the control shows 1h when the oldest blocking ask opened ninety minutes ago", () => {
  const now = spyOn(Date, "now").mockReturnValue(Date.parse("2026-09-11T01:30:00Z"));
  const asks = [
    ask("ask-newer", { created_at: "2026-09-11T01:10:00Z" }),
    ask("ask-oldest", { created_at: "2026-09-11T00:00:00Z" }),
  ];
  try {
    expect(blockedOnYouText(needsYou(asks, [], "alice", []))).toBe(
      "Blocked on you: 2 items, oldest 1h"
    );
  } finally {
    now.mockRestore();
  }
});

test("a request whose time cannot be read still counts, and the control's age comes from the rest", () => {
  const unreadable = request("record-1", "yesterday");
  const threeHoursAgo = request(
    "record-2",
    new Date(Date.now() - 3 * 60 * 60 * 1000).toISOString()
  );

  expect(blockedOnYouText(needsYou([], [unreadable, threeHoursAgo], "alice", []))).toBe(
    "Blocked on you: 2 items, oldest 3h"
  );
  expect(blockedOnYouText(needsYou([], [unreadable], "alice", []))).toBe("Blocked on you: 1 item");
});

test("an expired credential request is neither counted nor the oldest", () => {
  const pending = {
    ...request("record-1", new Date(Date.now() - 3 * 60 * 60 * 1000).toISOString()),
    state: "pending" as const,
  };
  const expired = {
    ...request("record-2", new Date(Date.now() - 2 * 24 * 60 * 60 * 1000).toISOString()),
    expires_at: new Date(Date.now() - 24 * 60 * 60 * 1000).toISOString(),
    state: "expired" as const,
  };

  expect(blockedOnYouText(needsYou([], [pending, expired], "alice", []))).toBe(
    "Blocked on you: 1 item, oldest 3h"
  );
  expect(needsYou([], [expired], "alice", []).count).toBe(0);
});

test("the count is the reader's own questions, and no question before the login resolves", () => {
  const asks = [
    ask("ask-mine"),
    ask("ask-bob", { issue: { assignee: "bob", key: "CORE-2", title: "Bob's" } }),
    ask("ask-nobody", { issue: { assignee: null, key: "CORE-3", title: "Nobody's" } }),
    ask("ask-doc", { issue: undefined, issue_key: null }),
    ask("ask-agent", { waiting_on: "agent" }),
  ];

  expect(needsYou(asks, [request("record-1", "yesterday")], undefined, []).count).toBe(1);
  expect(needsYou(asks, [], "alice", []).count).toBe(1);
});

test("a command-bar plan that waits for the reader counts, and an older one is the oldest", () => {
  const now = spyOn(Date, "now").mockReturnValue(Date.parse("2026-09-11T05:00:00Z"));
  const asks = [ask("ask-mine", { created_at: "2026-09-11T04:00:00Z" })];
  try {
    expect(blockedOnYouText(needsYou(asks, [], "alice", [{ at: "2026-09-11T02:00:00Z" }]))).toBe(
      "Blocked on you: 2 items, oldest 3h"
    );
  } finally {
    now.mockRestore();
  }
});
