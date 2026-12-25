import { expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";

import { alice, conversationComment } from "../../__tests__/draft-matrix-fixture";
import { useListedReplies } from "./conversation-model";

test("a deletion a read shows for a row the pages still carry reads deleted", () => {
  const parent = conversationComment("parent", "Parent", "2026-09-20T00:00:00Z", alice);
  const deleted = { ...parent, body: "", deleted_at: "2026-09-20T00:05:00Z", deleted_by: alice };
  const carried = new Set([parent.id]);
  const view = renderHook(({ comments }) => useListedReplies("CORE-1", [], comments, carried), {
    initialProps: { comments: [parent] },
  });
  expect(view.result.current.get(parent.id)).toBeUndefined();
  view.rerender({ comments: [deleted] });
  expect(view.result.current.get(parent.id)).toBe("deleted");
  view.rerender({ comments: [parent] });
  expect(view.result.current.get(parent.id)).toBe("deleted");
});
