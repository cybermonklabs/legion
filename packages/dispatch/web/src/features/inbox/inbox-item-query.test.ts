import { expect, spyOn, test } from "bun:test";
import type { CommentRead } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { api } from "../../api/client";
import { agentRow, replyRow } from "../threads/replies-fixture";
import { answerEntry } from "./done-fixture";
import { issueAsk } from "./inbox-fixture";
import { listRowItemQuery } from "./inbox-list-pane";

test("an ask and an answered ask are read as the ask's thread, which the pane reads", () => {
  expect(listRowItemQuery({ ask: issueAsk({ id: "ask-1" }), kind: "ask" })?.queryKey).toEqual([
    "ask-thread",
    "ask-1",
  ]);
  expect(
    listRowItemQuery({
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
    listRowItemQuery({ kind: "thread", thread: replyRow("ask-3", { kind: "ask" }) })?.queryKey
  ).toEqual(["ask-thread", "ask-3"]);
});

test("a comment thread and an issue message thread are read by the reads their panes use", () => {
  expect(listRowItemQuery({ kind: "thread", thread: replyRow("comment-1") })?.queryKey).toEqual([
    "comment",
    "comment-1",
  ]);
  expect(
    listRowItemQuery({ kind: "thread", thread: replyRow("message-1", { kind: "message" }) })
      ?.queryKey
  ).toEqual(["comment", "message-1"]);
});

test("a thread of an unknown kind has no read", () => {
  expect(
    listRowItemQuery({ kind: "thread", thread: { ...replyRow("note-1"), kind: "note" } })
  ).toBeUndefined();
});

test("an agent conversation is read by its first message's id, which Dispatch refuses to a reader who may not see it", async () => {
  const read = spyOn(api, "getComment").mockResolvedValue({
    comment: { id: "message-9" },
    replies: [],
  } as unknown as CommentRead);
  try {
    const query = listRowItemQuery({
      kind: "thread",
      thread: agentRow("message-9", { session: { id: "planner", name: "Planner" } }),
    });
    expect(query?.queryKey).toEqual(["comment", "message-9"]);
    if (query === undefined) throw new Error("an agent conversation has a read");
    await new QueryClient().fetchQuery({ queryFn: query.queryFn, queryKey: query.queryKey });
    expect(read).toHaveBeenCalledWith("message-9");
  } finally {
    read.mockRestore();
  }
});
