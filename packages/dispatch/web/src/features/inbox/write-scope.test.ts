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
  ["/?type=reply", true, { type: ["reply"] }],
  // An answered question's thread is a Question row, so a list of questions can hold a thread.
  ["/?type=question", true, { type: ["question"] }],
  // A Reply row can carry any priority, `none` included; an Agent row carries none, which the
  // filter reads as `none`.
  ["/?type=reply&priority=P0", true, { priority: ["P0"], type: ["reply"] }],
  ["/?type=approval&priority=none", true, { priority: ["none"], type: ["approval"] }],
  ["/?type=agent&priority=none", true, { priority: ["none"], type: ["reply"] }],
  ["/?type=agent&priority=P0,none", true, { priority: ["P0", "none"], type: ["reply"] }],
  ["/?priority=P0", true, { priority: ["P0"] }],
  // The same for a project.
  ["/?type=reply&project=CORE", true, { project: ["CORE"], type: ["reply"] }],
  ["/?type=agent&project=none", true, { project: ["none"], type: ["reply"] }],
  ["/?project=CORE", true, { project: ["CORE"] }],
  // No thread row carries an urgency, which the filter reads as `none`.
  ["/?urgency=high", false, { urgency: ["high"] }],
  ["/?urgency=none", true, { urgency: ["none"] }],
  ["/?urgency=high,none", true, { urgency: ["high", "none"] }],
  ["/?type=decision&urgency=high", false, { type: ["decision"], urgency: ["high"] }],
  ["/?type=reply&urgency=none", true, { type: ["reply"], urgency: ["none"] }],
  // One kind of thread row must pass every filter.
  ["/?type=agent,question&priority=P0", true, { priority: ["P0"], type: ["reply", "question"] }],
  [
    "/?type=agent,reply&priority=P0&urgency=high",
    false,
    { priority: ["P0"], type: ["reply"], urgency: ["high"] },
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
// every type picked - writes by kind, through the routes every build serves.
const writes: readonly (readonly [name: string, filters: InboxFilters, scope: InboxWriteScope])[] =
  [
    ["no Type filter", {}, { kind: ["reply", "agent"] }],
    [
      "every type",
      { type: ["reply", "approval", "decision", "question"] },
      { kind: ["reply", "agent"] },
    ],
    ["Question", { type: ["question"] }, { type: ["question"] }],
    ["Threads", { type: ["reply"] }, { type: ["comment", "message", "agent"] }],
    [
      "Threads without a project",
      { project: ["none"], type: ["reply"] },
      { project: ["none"], type: ["comment", "message", "agent"] },
    ],
    [
      "Threads and Approval",
      { type: ["reply", "approval"] },
      { type: ["approval", "comment", "message", "agent"] },
    ],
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
  expect(written({ type: ["reply"] })).toEqual(["agent", "comment", "message"]);
  expect(written({ type: ["question"] })).toEqual(["question"]);
  expect(written({ type: ["approval", "reply"] })).toEqual([
    "agent",
    "approval",
    "comment",
    "message",
  ]);
  // An Agent row carries no priority, so a priority narrowing leaves it out.
  expect(written({ priority: ["none"], type: ["reply", "decision"] })).toEqual([
    "agent",
    "comment",
    "decision",
    "message",
  ]);
  expect(written({ priority: ["P0"], type: ["reply", "decision"] })).toEqual([]);
});

const threadScopes: readonly (readonly [InboxFilters, boolean, boolean])[] = [
  [{}, true, true],
  [{ priority: ["P0"] }, true, false],
  [{ priority: ["none"] }, false, true],
  [{ project: ["CORE"] }, true, false],
  [{ project: ["none"] }, false, true],
  [{ urgency: ["high"] }, false, false],
  [{ urgency: ["none"] }, true, true],
];

test.each(threadScopes)(
  "a Threads write under %p covers Reply rows: %p and Agent rows: %p",
  (filters, reply, agent) => {
    const scope = inboxWriteScope({ ...filters, type: ["reply"] });
    const fields = { priority: 0, resolved_priority: 0, project: "CORE" } as const;
    expect(inWriteScope(replyRow("c1", { ...fields, kind: "comment" }), scope)).toBe(reply);
    expect(inWriteScope(replyRow("m1", { ...fields, kind: "message" }), scope)).toBe(reply);
    expect(inWriteScope(agentRow("a1"), scope)).toBe(agent);
    expect(inWriteScope(threads.question as MyReplyRow, scope)).toBe(false);
  }
);
