import { expect, test } from "bun:test";

import { api } from "../api/client";
import { alice, conversationComment, stubLists } from "./draft-matrix-fixture";

test("the comment-thread stub answers a cursor between two equal activity times as the route does", async () => {
  const at = "2026-09-20T00:00:00Z";
  const first = conversationComment("00000000-0000-4000-8000-000000000001", "First", at, alice);
  const second = conversationComment("00000000-0000-4000-8000-000000000002", "Second", at, alice);
  const stub = stubLists({ comments: [second, first] });
  try {
    const page = await api.listCommentThreads("CORE-1", {
      before: "2026-09-20T00:00:00.000001Z,00000000-0000-4000-8000-000000000000",
      limit: 1,
      order: "conversation",
    });
    expect({
      before: page.before,
      ids: (page.threads ?? []).map((row) => row.comment.id),
      remaining: page.remaining,
    }).toEqual({
      before: `${at},${first.id}`,
      ids: [first.id],
      remaining: 1,
    });
  } finally {
    stub.restore();
  }
});
