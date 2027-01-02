import { expect, test } from "bun:test";

import { replyRow } from "../threads/replies-fixture";
import { threadsItemQuery } from "./threads-item-query";

test("a hand-off row is read as the hand-off", () => {
  expect(
    threadsItemQuery("CORE-1")({
      handoff: {
        author: {
          id: "e2e-implementer",
          kind: "session",
          origin: { session_title: "Implementer" },
        },
        created_at: "2026-11-26T09:00:00Z",
        id: "handoff-1",
        issue_key: "CORE-1",
        phase: "implement",
        version: 1,
      },
      kind: "handoff",
    })?.queryKey
  ).toEqual(["handoff", "handoff-1"]);
});

test("a message thread on the tab is read under the tab's issue", () => {
  expect(
    threadsItemQuery("CORE-7")({
      kind: "thread",
      thread: replyRow("message-1", { issue: undefined, kind: "message" }),
    })?.queryKey
  ).toEqual(["issue-message", "CORE-7", "message-1"]);
});

test("an ask and a comment thread on the tab are read as on the Inbox", () => {
  const itemQuery = threadsItemQuery("CORE-1");
  expect(
    itemQuery({ kind: "thread", thread: replyRow("ask-1", { kind: "ask" }) })?.queryKey
  ).toEqual(["ask-thread", "ask-1"]);
  expect(itemQuery({ kind: "thread", thread: replyRow("comment-1") })?.queryKey).toEqual([
    "comment",
    "comment-1",
  ]);
});
