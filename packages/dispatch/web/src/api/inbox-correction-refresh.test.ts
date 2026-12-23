import { expect, test } from "bun:test";

import { eventRefreshTargets } from "./event-refresh";
import { myRepliesKey } from "./queries";
import type { DispatchEvent } from "./types";

function threadEvent(type: string): DispatchEvent {
  const event = {
    actor: { id: "bob", kind: "user" },
    created_at: "2026-11-18T00:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: true,
    payload: {
      id: "11111111-2222-4333-8444-555555555555",
      issue_key: "CORE-1",
      thread_logins: ["alice", "bob"],
    },
    project: "CORE",
    seq: 1,
    type,
  };
  return event as unknown as DispatchEvent;
}

function refetchesInbox(type: string): boolean {
  return eventRefreshTargets(threadEvent(type), "alice").some(
    (target) => JSON.stringify(target.queryKey) === JSON.stringify(myRepliesKey)
  );
}

test("a new post in a thread of the viewer's refetches the Inbox rows", () => {
  expect(refetchesInbox("comment.created")).toBe(true);
  expect(refetchesInbox("message.created")).toBe(true);
});

for (const type of ["comment.edited", "comment.deleted", "message.edited", "message.deleted"]) {
  test(`${type} in a thread of the viewer's refetches the Inbox rows`, () => {
    expect(refetchesInbox(type)).toBe(true);
  });
}
