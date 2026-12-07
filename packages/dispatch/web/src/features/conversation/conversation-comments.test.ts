import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { commentThreadPage } from "../../__tests__/draft-matrix-fixture";
import { api } from "../../api/client";
import type { Comment } from "../../api/types";
import { comment } from "../margin/margin-fixture";
import { conversationCommentsQuery, pagedComments } from "./conversation-comments";

/** A comment on CORE-1 written at `createdAt`, in reply to `replyTo` where it names one. */
function written(id: string, createdAt: string, replyTo: string | null = null): Comment {
  return { ...comment, anchor: null, created_at: createdAt, id, reply_to: replyTo };
}

// The Conversation draws a card again only where its records are new objects
// (`sameConversation`). The pages are the newest activity first, so a thread written above the
// others moves each of them down a place, and TanStack's sharing, which matches the answers place
// by place, would hand every comment a new object and draw every card again. The read keeps each
// comment the new answer holds unchanged as the object it held, by id, and hands a comment that
// changed its new value.
test("a new thread at the top of the Conversation's comments keeps every unchanged comment's object", async () => {
  const older = [
    written("a", "2026-09-09T00:00:00Z"),
    written("a-reply", "2026-09-09T00:01:00Z", "a"),
    written("b", "2026-09-09T00:02:00Z"),
  ];
  let answer = older;
  // Each answer is new objects, as each answer of the route is.
  const read = spyOn(api, "listCommentThreads").mockImplementation(async () =>
    commentThreadPage(structuredClone(answer))
  );
  const client = new QueryClient();
  try {
    const query = conversationCommentsQuery("CORE-1");
    await client.fetchInfiniteQuery(query);
    const held = new Map(
      pagedComments(client.getQueryData(query.queryKey)).map((row) => [row.id, row])
    );
    answer = [
      ...older.map((row) => (row.id === "a-reply" ? { ...row, body: "edited" } : row)),
      written("c", "2026-09-09T00:03:00Z"),
    ];
    await client.refetchQueries({ queryKey: query.queryKey });
    expect(
      pagedComments(client.getQueryData(query.queryKey)).map((row) => ({
        id: row.id,
        kept: row === held.get(row.id),
      }))
    ).toEqual([
      { id: "c", kept: false },
      { id: "b", kept: true },
      { id: "a", kept: true },
      { id: "a-reply", kept: false },
    ]);
  } finally {
    read.mockRestore();
    client.clear();
  }
});

// The issue's default tab reads its comments as one flat list (the margin's, `["comments", key]`)
// before the reader opens the Conversation, whose pages answer the same comments again, each a
// new object of the same shape. A page's comment deep-equal to the list's comes out as the list's
// object, so the two reads hold one copy of it; one that differs keeps the page's values.
test("a page's comment deep-equal to the issue's flat list's comes out as the flat list's object", async () => {
  const flat = [
    written("a", "2026-09-09T00:00:00Z"),
    written("a-reply", "2026-09-09T00:01:00Z", "a"),
    written("b", "2026-09-09T00:02:00Z"),
  ];
  // Each answer is new objects, as each answer of the route is; "b" was edited since the list.
  const read = spyOn(api, "listCommentThreads").mockImplementation(async () =>
    commentThreadPage(
      structuredClone(flat.map((row) => (row.id === "b" ? { ...row, body: "edited" } : row)))
    )
  );
  const client = new QueryClient();
  try {
    client.setQueryData(["comments", "CORE-1"], flat);
    const query = conversationCommentsQuery("CORE-1");
    await client.fetchInfiniteQuery(query);
    expect(
      pagedComments(client.getQueryData(query.queryKey)).map((row) => ({
        body: row.body,
        id: row.id,
        listed: row === flat.find((listed) => listed.id === row.id),
      }))
    ).toEqual([
      { body: "edited", id: "b", listed: false },
      { body: comment.body, id: "a", listed: true },
      { body: comment.body, id: "a-reply", listed: true },
    ]);
  } finally {
    read.mockRestore();
    client.clear();
  }
});
