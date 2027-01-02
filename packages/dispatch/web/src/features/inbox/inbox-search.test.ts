import { expect, test } from "bun:test";

import type { InboxRow, MyReplyRow } from "@legion/contracts";
import { searchWords } from "../agents/agent-search";
import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { issueAsk } from "./inbox-fixture";
import { matchesInboxSearch } from "./inbox-search";

function matches(ask: InboxRow, query: string): boolean {
  return matchesInboxSearch({ ask, kind: "ask" }, searchWords(query));
}

function matchesThread(thread: MyReplyRow, query: string): boolean {
  return matchesInboxSearch({ kind: "thread", thread }, searchWords(query));
}

const sessionAuthor = {
  id: "session-7",
  kind: "session",
  origin: { session_title: "Migration runner" },
  owner: "ana@example.com",
} as const;

test("an empty query matches every row", () => {
  expect(matches(issueAsk(), "")).toBe(true);
  expect(matches(issueAsk(), "   ")).toBe(true);
});

test("every word must match, in any order and in any case", () => {
  const ask = issueAsk({ issue: { assignee: "alice", key: "CORE-1", title: "Fix the thing" } });
  expect(matches(ask, "fix thing")).toBe(true);
  expect(matches(ask, "thing fix")).toBe(true);
  expect(matches(ask, "FIX The Thing")).toBe(true);
  expect(matches(ask, "fix migration")).toBe(false);
});

test("the issue key, its title, the question and the author are each matched", () => {
  const ask = issueAsk({
    author: sessionAuthor,
    issue: { assignee: "alice", key: "CORE-12", title: "Ship the migration" },
    issue_key: "CORE-12",
    question: "Approve the plan for CORE-12?",
  });
  expect(matches(ask, "core-12")).toBe(true);
  expect(matches(ask, "core")).toBe(true);
  expect(matches(ask, "ship migration")).toBe(true);
  expect(matches(ask, "approve plan")).toBe(true);
  expect(matches(ask, "session-7")).toBe(true);
  expect(matches(ask, "migration runner")).toBe(true);
  expect(matches(ask, "ana@example.com")).toBe(true);
});

test("an approval request matches the words of its generated question", () => {
  const ask = issueAsk({
    kind: "approval",
    question: "Review requested on rollout-plan: please check the cutover order",
  });
  expect(matches(ask, "review requested")).toBe(true);
  expect(matches(ask, "cutover order")).toBe(true);
});

test("a document's name matches only where the row has no issue", () => {
  const document = { name: "Rollout plan", project: "CORE", slug: "rollout" };
  const documentAsk = issueAsk({ document, issue: undefined, issue_key: null });
  expect(matches(documentAsk, "rollout plan")).toBe(true);

  const onIssue = issueAsk({ document });
  expect(matches(onIssue, "rollout plan")).toBe(false);
  expect(matches(onIssue, "core-1")).toBe(true);
});

test("an agent title the ask does not carry never matches, whatever a registry knows", () => {
  const ask = issueAsk({ author: { id: "session-7", kind: "session" } });
  expect(matches(ask, "session-7")).toBe(true);
  expect(matches(ask, "migration runner")).toBe(false);
});

test("a Reply row matches its issue, its subject and whoever wrote in it last", () => {
  const thread = replyRow("c1", {
    issue: { key: "CORE-12", title: "Ship the migration" },
    subject: "How far back does a replay go?",
  });
  expect(matchesThread(thread, "")).toBe(true);
  expect(matchesThread(thread, "core-12")).toBe(true);
  expect(matchesThread(thread, "ship migration")).toBe(true);
  expect(matchesThread(thread, "replay back")).toBe(true);
  expect(matchesThread(thread, "s1")).toBe(true);
  expect(matchesThread(thread, "rollout")).toBe(false);

  const bySession = replyRow("c1", { reply: { ...thread.reply, author: sessionAuthor } });
  expect(matchesThread(bySession, "migration runner")).toBe(true);
  expect(matchesThread(bySession, "ana@example.com")).toBe(true);
});

test("a thread's document name matches only where the row has no issue, as an ask's does", () => {
  const document = { name: "Rollout plan", project: "CORE", slug: "rollout" };
  expect(matchesThread(replyRow("c1", { document, issue: undefined }), "rollout plan")).toBe(true);
  expect(matchesThread(replyRow("c1", { document }), "rollout plan")).toBe(false);
});

test("an Agent row matches the session it was sent to, by id and by the name Dispatch knows", () => {
  const thread = plannerAgentRow();
  expect(matchesThread(thread, "planner")).toBe(true);
  expect(matchesThread(thread, "have a look")).toBe(true);
  expect(matchesThread(thread, "core-1")).toBe(false);
});
