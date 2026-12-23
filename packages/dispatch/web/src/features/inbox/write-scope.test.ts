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
  ["/?type=question", true, { type: ["question"] }],
  ["/?type=comment&priority=P0", true, { priority: ["P0"], type: ["comment"] }],
  ["/?type=approval&priority=none", true, { priority: ["none"], type: ["approval"] }],
  ["/?type=agent&priority=P0", false, { priority: ["P0"], type: ["agent"] }],
  ["/?type=agent&priority=none", true, { priority: ["none"], type: ["agent"] }],
  ["/?type=agent&priority=P0,none", true, { priority: ["P0", "none"], type: ["agent"] }],
  ["/?priority=P0", true, { priority: ["P0"] }],
  ["/?type=message&project=CORE", true, { project: ["CORE"], type: ["message"] }],
  ["/?type=agent&project=CORE", false, { project: ["CORE"], type: ["agent"] }],
  ["/?type=agent&project=none", true, { project: ["none"], type: ["agent"] }],
  ["/?project=CORE", true, { project: ["CORE"] }],
  ["/?urgency=high", false, { urgency: ["high"] }],
  ["/?urgency=none", true, { urgency: ["none"] }],
  ["/?urgency=high,none", true, { urgency: ["high", "none"] }],
  ["/?type=decision&urgency=high", false, { type: ["decision"], urgency: ["high"] }],
  ["/?type=comment&urgency=none", true, { type: ["comment"], urgency: ["none"] }],
  ["/?type=agent&urgency=none", true, { type: ["agent"], urgency: ["none"] }],
  ["/?type=agent,question&priority=P0", true, { priority: ["P0"], type: ["agent", "question"] }],
  [
    "/?type=agent,comment&priority=P0&urgency=high",
    false,
    { priority: ["P0"], type: ["agent", "comment"], urgency: ["high"] },
  ],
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

const writes: readonly (readonly [name: string, filters: InboxFilters, scope: InboxWriteScope])[] =
  [
    ["no Type filter", {}, { kind: ["reply", "agent"] }],
    [
      "every type",
      { type: ["agent", "message", "comment", "approval", "decision", "question"] },
      { kind: ["reply", "agent"] },
    ],
    ["Question", { type: ["question"] }, { type: ["question"] }],
    ["Comment and Message", { type: ["comment", "message"] }, { type: ["comment", "message"] }],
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

function written(filters: InboxFilters): string[] {
  const scope = inboxWriteScope(filters);
  return Object.keys(threads).filter((name) => inWriteScope(threads[name] as MyReplyRow, scope));
}

test("a write narrowed by type takes the threads of those types and no other, as the server does", () => {
  expect(written({})).toEqual(["agent", "approval", "comment", "decision", "message", "question"]);
  expect(written({ type: ["comment", "message"] })).toEqual(["comment", "message"]);
  expect(written({ type: ["question"] })).toEqual(["question"]);
  expect(written({ type: ["approval", "agent"] })).toEqual(["agent", "approval"]);
  expect(written({ priority: ["none"], type: ["agent", "decision"] })).toEqual([
    "agent",
    "decision",
  ]);
  expect(written({ priority: ["P0"], type: ["agent", "decision"] })).toEqual([]);
});
