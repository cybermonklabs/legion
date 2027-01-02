import { expect, spyOn, test } from "bun:test";

import type { InboxRow } from "@legion/contracts";
import { blockedOnYouText, needsYou } from "./BlockedOnYou";
import { withWaitingOnPerson } from "./inbox-fixture";

function hoursAgo(hours: number): string {
  return new Date(Date.now() - hours * 60 * 60 * 1000).toISOString();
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
    expect(blockedOnYouText(needsYou(asks, null, "alice"))).toBe(
      "Blocked on you: 2 items, oldest 1h"
    );
  } finally {
    now.mockRestore();
  }
});

test("requests counted while the oldest one's time is not known count, and the control names no age, since that one may be the oldest", () => {
  const asks = [ask("ask-1", { created_at: hoursAgo(3) })];
  const undated = { count: 1, oldest: undefined };

  expect(blockedOnYouText(needsYou(asks, undated, "alice"))).toBe("Blocked on you: 2 items");
  expect(blockedOnYouText(needsYou([], undated, "alice"))).toBe("Blocked on you: 1 item");
  expect(blockedOnYouText(needsYou(asks, { ...undated, count: 0 }, "alice"))).toBe(
    "Blocked on you: 1 item, oldest 3h"
  );
});

test("the control's age is the older of the oldest request and the oldest ask", () => {
  const waiting = { count: 60, oldest: hoursAgo(5) };

  expect(blockedOnYouText(needsYou([], waiting, "alice"))).toBe(
    "Blocked on you: 60 items, oldest 5h"
  );
  for (const [askedHoursAgo, oldest] of [
    [1, "5h"],
    [7, "7h"],
  ] as const) {
    const asks = [ask("ask-1", { created_at: hoursAgo(askedHoursAgo) })];
    expect(blockedOnYouText(needsYou(asks, waiting, "alice"))).toBe(
      `Blocked on you: 61 items, oldest ${oldest}`
    );
  }
});

test("the count is the reader's own questions, and no question before the login resolves", () => {
  const asks = [
    ask("ask-mine"),
    ask("ask-bob", { issue: { assignee: "bob", key: "CORE-2", title: "Bob's" } }),
    ask("ask-nobody", { issue: { assignee: null, key: "CORE-3", title: "Nobody's" } }),
    ask("ask-doc", { issue: undefined, issue_key: null }),
    ask("ask-agent", { waiting_on: "agent" }),
  ];

  expect(needsYou(asks, { count: 1, oldest: hoursAgo(1) }, undefined).count).toBe(1);
  expect(needsYou(asks, null, "alice").count).toBe(1);
});
