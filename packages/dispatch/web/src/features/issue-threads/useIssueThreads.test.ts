import { expect, test } from "bun:test";

import type { Ask, InboxRow, MyReplyThreadRow } from "@legion/contracts";
import { openAsk } from "../inbox/ask-card-fixture";
import { waitingEntries } from "./useIssueThreads";
import { waitingRows } from "./waiting";

function reply(
  id: string,
  unread: boolean,
  rootAuthor: MyReplyThreadRow["root_author"],
  kind: MyReplyThreadRow["kind"] = "message"
): MyReplyThreadRow {
  return {
    issue: { key: "CORE-1", title: "Threads of one issue" },
    kind,
    priority_from: null,
    read_through: "2026-11-26T11:38:06Z",
    ref: `/issues/CORE-1/messages/${id}`,
    reply: {
      author: { id: "session-1", kind: "session" },
      created_at: "2026-11-26T11:38:06Z",
      first_line: "Done.",
      id: `${id}-reply`,
      kind: "reply",
    },
    resolved_priority: null,
    root_author: rootAuthor,
    subject: "Is the mirror caught up?",
    thread_id: id,
    unread,
    unread_count: unread ? 1 : 0,
    version: 0,
  };
}

test("Waiting on you keeps the unread replies to the viewer, less the threads the project's daemon started", () => {
  const rows = [
    reply("mine", true, { id: "alice", kind: "user" }),
    reply("read", false, { id: "alice", kind: "user" }),
    reply("daemon", true, { id: "legion-daemon:CORE", kind: "session" }),
    reply("other-daemon", true, { id: "legion-daemon:OPS", kind: "session" }),
  ];

  expect(waitingRows(rows, "CORE-1").map((row) => row.thread_id)).toEqual(["mine", "other-daemon"]);
  expect(waitingRows(null, "CORE-1")).toEqual([]);
});

function inboxAsk(overrides: Partial<Ask>, snoozedUntil: string | null = null): InboxRow {
  return {
    ...openAsk(overrides),
    issue: { assignee: "alice", key: overrides.issue_key ?? "CORE-1", title: "Fix the thing" },
    last_reply: null,
    priority: null,
    priority_from: null,
    resolved_priority: null,
    snoozed_until: snoozedUntil,
    thread: {
      answers: null,
      claimant: null,
      edits: null,
      followers: null,
      replies: null,
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
    },
  };
}

test("Waiting on you holds the issue's open asks that wait on the viewer, as the Inbox counts them, beside the unread replies, newest first and each thread once", () => {
  const asks = [
    inboxAsk({ created_at: "2026-11-26T12:00:00Z", id: "ask-mine" }),
    inboxAsk({ id: "ask-bob", waiting_on_person: "bob" }),
    inboxAsk({ id: "ask-agent", waiting_on: "agent" }),
    inboxAsk({ id: "ask-elsewhere", issue_key: "CORE-2" }),
    inboxAsk({ id: "ask-snoozed" }, "2999-01-01T00:00:00Z"),
    inboxAsk({ created_at: "2026-11-20T00:00:00Z", id: "both" }),
  ];
  const replies = [
    reply("mine", true, { id: "alice", kind: "user" }),
    reply("daemon", true, { id: "legion-daemon:CORE", kind: "session" }),
    reply("both", true, { id: "session-1", kind: "session" }, "ask"),
  ];
  const issue = {
    key: "CORE-1",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    title: "Fix the thing",
  };

  const entries = waitingEntries(issue, replies, asks, "alice");

  expect(entries.map((entry) => entry.thread.thread_id)).toEqual(["ask-mine", "mine", "both"]);
  expect(entries.map((entry) => entry.row.kind)).toEqual(["ask", "thread", "ask"]);
  expect(waitingEntries(issue, replies, asks, undefined).map((entry) => entry.row.kind)).toEqual([
    "thread",
    "thread",
  ]);

  const raised = waitingEntries({ ...issue, priority: 1 }, replies, asks, "alice");
  expect(raised.map((entry) => entry.thread.priority)).toEqual([1, 1, 1]);
});
