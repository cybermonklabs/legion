import { expect, test } from "bun:test";
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
import type { DispatchEvent } from "@legion/contracts";
import { eventRefreshTargets } from "./event-refresh";
import { myRepliesKey } from "./queries";
=======
import { QueryClient } from "@tanstack/react-query";

import { eventRefreshTargets } from "./event-refresh";
import { refreshQueries } from "./query-refresh";
import { inboxThreadsKey, myRepliesKey } from "./queries";
import type { DispatchEvent } from "./types";
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb

const messageID = "11111111-2222-4333-8444-555555555555";

function threadEvent(
  type: string,
  logins = ["alice", "bob"],
  target: string | null = null
): DispatchEvent {
  const event = {
    actor: { id: "bob", kind: "user" },
    created_at: "2026-11-18T00:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: true,
    payload: {
      id: messageID,
      issue_key: "CORE-1",
      target,
      thread_logins: logins,
    },
    project: "CORE",
    seq: 1,
    type,
  };
  return event as unknown as DispatchEvent;
}

function refetchesInbox(type: string, logins?: string[], target?: string | null): boolean {
  return eventRefreshTargets(threadEvent(type, logins, target), "alice").some(
    (target) => JSON.stringify(target.queryKey) === JSON.stringify(myRepliesKey)
  );
}

for (const type of ["comment.edited", "comment.deleted", "message.edited", "message.deleted"]) {
  test(`${type} in a thread of the viewer's refetches the Inbox rows`, () => {
    expect(refetchesInbox(type)).toBe(true);
  });
}

test("an untargeted issue reply can move the Inbox without naming the viewer", () => {
  expect(refetchesInbox("message.answered", ["bob"])).toBe(true);
  expect(refetchesInbox("message.answered", ["bob"], "role:tester")).toBe(false);
});

for (const type of ["message.edited", "message.deleted"]) {
  test(`${type} refreshes a cached message preview without naming the viewer`, () => {
    const client = new QueryClient();
    const root = [...inboxThreadsKey, "root"];
    const reply = [...inboxThreadsKey, "reply"];
    const other = [...inboxThreadsKey, "other"];
    const row = { issue: { key: "CORE-1" }, kind: "message", thread_id: "older-root" };
    client.setQueryData(root, { rows: [{ ...row, thread_id: messageID }] });
    client.setQueryData(reply, { pages: [{ rows: [{ ...row, reply: { id: messageID } }] }] });
    client.setQueryData(other, { rows: [row] });
    try {
      refreshQueries(client, eventRefreshTargets(threadEvent(type, ["bob"]), "alice"));
      expect(client.getQueryState(root)?.isInvalidated).toBe(true);
      expect(client.getQueryState(reply)?.isInvalidated).toBe(true);
      expect(client.getQueryState(other)?.isInvalidated).toBe(false);
    } finally {
      client.clear();
    }
  });
}
