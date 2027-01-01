import { expect, test } from "bun:test";
import { replyRow } from "../../threads/replies-fixture";
import { checkInIssueOf } from "./check-in-rows";

test("a deleted first comment does not offer a check-in", () => {
  const live = replyRow("comment-1");
  expect(checkInIssueOf(live)).toBe("CORE-1");
  expect(checkInIssueOf({ ...live, deleted_at: "2026-10-12T00:05:00Z" })).toBeUndefined();
});
