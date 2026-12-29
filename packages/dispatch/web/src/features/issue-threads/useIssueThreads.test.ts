import { expect, test } from "bun:test";

import type { MyReplyThreadRow } from "../../api/types";
import { waitingRows } from "./useIssueThreads";

function reply(
  id: string,
  unread: boolean,
  rootAuthor: MyReplyThreadRow["root_author"]
): MyReplyThreadRow {
  return {
    issue: { key: "CORE-1", title: "Threads of one issue" },
    kind: "message",
    priority_from: null,
    read_through: "2026-11-26T11:38:06Z",
    ref: `/issues/CORE-1/messages/${id}`,
    reply: {
      author: { id: "session-1", kind: "session" },
      created_at: "2026-11-26T11:38:06Z",
      first_line: "Done.",
      id: `${id}-reply`,
      kind: "reply",
    },
    resolved_priority: null,
    root_author: rootAuthor,
    subject: "Is the mirror caught up?",
    thread_id: id,
    unread,
    unread_count: unread ? 1 : 0,
    version: 0,
  };
}

test("Waiting on me keeps the unread replies to the viewer, less the threads the project's daemon started", () => {
  const rows = [
    reply("mine", true, { id: "alice", kind: "user" }),
    reply("read", false, { id: "alice", kind: "user" }),
    reply("daemon", true, { id: "legion-daemon:CORE", kind: "session" }),
    reply("other-daemon", true, { id: "legion-daemon:OPS", kind: "session" }),
  ];

  expect(waitingRows(rows, "CORE-1").map((row) => row.thread_id)).toEqual(["mine", "other-daemon"]);
  expect(waitingRows(null, "CORE-1")).toEqual([]);
});
