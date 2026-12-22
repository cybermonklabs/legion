import { expect, test } from "bun:test";

import type { MyReplyRow } from "../../api/types";
import { agentRow, replyRow } from "../threads/replies-fixture";
import type { InboxFilters } from "./grouping";
import {
  canListThreadRows,
  type InboxWriteScope,
  inboxWriteScope,
  inWriteScope,
} from "./write-scope";

const viewer = "alice";

/** One narrowed list, by the address that names the row, and whether it can hold a thread row.
 *  A row that gives no assignee selection is the reader's own list, as an address that names no
 *  assignee is read. */
type Narrowing = readonly [
  address: string,
  holds: boolean,
  filters: InboxFilters,
  selection?: readonly string[],
];

const narrowings: readonly Narrowing[] = [
  ["/", true, {}],
  ["/?type=comment", true, { type: ["comment"] }],
  ["/?type=agent", true, { type: ["agent"] }],
  // An answered question's thread is a Question row, so a list of questions can hold a thread.
  ["/?type=question", true, { type: ["question"] }],
  // A Reply row can carry any priority, `none` included; an Agent row carries none, which the
  // filter reads as `none`.
  ["/?type=comment&priority=P0", true, { priority: ["P0"], type: ["comment"] }],
  ["/?type=approval&priority=none", true, { priority: ["none"], type: ["approval"] }],
  ["/?type=agent&priority=P0", false, { priority: ["P0"], type: ["agent"] }],
  ["/?type=agent&priority=none", true, { priority: ["none"], type: ["agent"] }],
  ["/?type=agent&priority=P0,none", true, { priority: ["P0", "none"], type: ["agent"] }],
  ["/?priority=P0", true, { priority: ["P0"] }],
  // The same for a project.
  ["/?type=comment&project=CORE", true, { project: ["CORE"], type: ["comment"] }],
  ["/?type=agent&project=CORE", false, { project: ["CORE"], type: ["agent"] }],
  ["/?type=agent&project=none", true, { project: ["none"], type: ["agent"] }],
  ["/?project=CORE", true, { project: ["CORE"] }],
  // No thread row carries an urgency, which the filter reads as `none`.
  ["/?urgency=high", false, { urgency: ["high"] }],
  ["/?urgency=none", true, { urgency: ["none"] }],
  ["/?urgency=high,none", true, { urgency: ["high", "none"] }],
  ["/?type=decision&urgency=high", false, { type: ["decision"], urgency: ["high"] }],
  ["/?type=comment&urgency=none", true, { type: ["comment"], urgency: ["none"] }],
  ["/?type=agent&urgency=none", true, { type: ["agent"], urgency: ["none"] }],
  // One kind of thread row must pass every filter.
  ["/?type=agent,question&priority=P0", true, { priority: ["P0"], type: ["agent", "question"] }],
  [
    "/?type=agent,comment&priority=P0&urgency=high",
    false,
    { priority: ["P0"], type: ["agent", "comment"], urgency: ["high"] },
  ],
  // A thread row is the reader's own and nobody else's.
  ["/?assignee=bob", false, {}, ["bob"]],
  ["/?assignee=alice", true, {}, ["alice"]],
  ["/?assignee=unassigned", false, {}, ["unassigned"]],
  ["/?assignee=everyone", true, {}, []],
  ["/?assignee=bob&assignee=alice", true, {}, ["bob", "alice"]],
];

test.each(narrowings)(
  "the list at %s can hold a thread row: %p",
  (_address, holds, filters, selection = [viewer]) => {
    expect(canListThreadRows(filters, selection, viewer)).toBe(holds);
  }
);

// The Type filter narrows a write by thread type, which only the routes by type take
// (`POST /api/v1/me/inbox/read-by-type`, `/dismiss-by-type`): a build that serves neither answers
// 404 rather than writing every thread of a kind. A list it does not narrow - nothing picked, or
// every type picked - writes by kind, through the routes every build serves. Comment names the
// message threads too, which a server of the build before answers as messages: every message is
// a comment with its id, so the Comment row it draws is the message thread.
const writes: readonly (readonly [name: string, filters: InboxFilters, scope: InboxWriteScope])[] =
  [
    ["no Type filter", {}, { kind: ["reply", "agent"] }],
    [
      "every type",
      { type: ["agent", "comment", "approval", "decision", "question"] },
      { kind: ["reply", "agent"] },
    ],
    ["Question", { type: ["question"] }, { type: ["question"] }],
    ["Comment", { type: ["comment"] }, { type: ["comment", "message"] }],
    ["Agent message", { type: ["agent"] }, { type: ["agent"] }],
    [
      "Approval at P1",
      { priority: ["P1"], type: ["approval"] },
      { priority: ["P1"], type: ["approval"] },
    ],
  ];

test.each(writes)("a list narrowed by %s writes its scope", (_name, filters, scope) => {
  expect(inboxWriteScope(filters)).toEqual(scope);
});

const threads: Readonly<Record<string, MyReplyRow>> = {
  agent: agentRow("agent"),
  approval: replyRow("approval", { ask_type: "approval", kind: "ask" }),
  comment: replyRow("comment", { kind: "comment" }),
  decision: replyRow("decision", { ask_type: "decision", kind: "ask" }),
  message: replyRow("message", { kind: "message" }),
  question: replyRow("question", { ask_type: "question", kind: "ask" }),
};

/** The threads, by the name they have above, that a write narrowed by `filters` takes. */
function written(filters: InboxFilters): string[] {
  const scope = inboxWriteScope(filters);
  return Object.keys(threads).filter((name) => inWriteScope(threads[name] as MyReplyRow, scope));
}

test("a write narrowed by type takes the threads of those types and no other, as the server does", () => {
  expect(written({})).toEqual(["agent", "approval", "comment", "decision", "message", "question"]);
  expect(written({ type: ["comment"] })).toEqual(["comment", "message"]);
  expect(written({ type: ["question"] })).toEqual(["question"]);
  expect(written({ type: ["approval", "agent"] })).toEqual(["agent", "approval"]);
  // An Agent row carries no priority, so a priority narrowing leaves it out.
  expect(written({ priority: ["none"], type: ["agent", "decision"] })).toEqual([
    "agent",
    "decision",
  ]);
  expect(written({ priority: ["P0"], type: ["agent", "decision"] })).toEqual([]);
});
