import { expect, spyOn, test } from "bun:test";
import type { MessageRead } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { api } from "../../api/client";
import { agentRow, replyRow } from "../threads/replies-fixture";
import { answerEntry } from "./done-fixture";
import { issueAsk } from "./inbox-fixture";
import { listRowItemQuery } from "./inbox-list-pane";

function inboxRowQuery(row: Parameters<typeof listRowItemQuery>[0]) {
  return listRowItemQuery(row, undefined);
}

test("an ask and an answered ask are read as the ask's thread, which the pane reads", () => {
  expect(inboxRowQuery({ ask: issueAsk({ id: "ask-1" }), kind: "ask" })?.queryKey).toEqual([
    "ask-thread",
    "ask-1",
  ]);
  expect(
    inboxRowQuery({
      answered: {
        entries: [answerEntry({ ask_id: "ask-2" })],
        handledAt: "2026-10-12T00:00:00Z",
        id: "ask-2",
        keptAt: undefined,
        thread: undefined,
      },
      kind: "answered",
    })?.queryKey
  ).toEqual(["ask-thread", "ask-2"]);
  expect(
    inboxRowQuery({ kind: "thread", thread: replyRow("ask-3", { kind: "ask" }) })?.queryKey
  ).toEqual(["ask-thread", "ask-3"]);
});

test("a comment thread and an issue message thread are read by the reads their panes use", () => {
  expect(inboxRowQuery({ kind: "thread", thread: replyRow("comment-1") })?.queryKey).toEqual([
    "comment",
    "comment-1",
  ]);
  expect(
    inboxRowQuery({ kind: "thread", thread: replyRow("message-1", { kind: "message" }) })?.queryKey
  ).toEqual(["issue-message", "CORE-1", "message-1"]);
});

test("a message thread with no issue and a thread of an unknown kind have no read", () => {
  expect(
    inboxRowQuery({
      kind: "thread",
      thread: replyRow("message-2", { issue: undefined, kind: "message" }),
    })
  ).toBeUndefined();
  expect(
    inboxRowQuery({ kind: "thread", thread: { ...replyRow("note-1"), kind: "note" } })
  ).toBeUndefined();
});

test("an agent conversation is read by its first message's id, which Dispatch refuses to a reader who may not see it", async () => {
  const read = spyOn(api, "getMessageThread").mockResolvedValue({
    message: { id: "message-9" },
    replies: [],
  } as unknown as MessageRead);
  try {
    const query = inboxRowQuery({
      kind: "thread",
      thread: agentRow("message-9", { session: { id: "planner", name: "Planner" } }),
    });
    expect(query?.queryKey).toEqual(["agents", "planner", "messages", "message", "message-9"]);
    if (query === undefined) throw new Error("an agent conversation has a read");
    await new QueryClient().fetchQuery({ queryFn: query.queryFn, queryKey: query.queryKey });
    expect(read).toHaveBeenCalledWith("message-9");
  } finally {
    read.mockRestore();
  }
});
