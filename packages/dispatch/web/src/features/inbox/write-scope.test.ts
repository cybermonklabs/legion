import { expect, test } from "bun:test";

import type { MyReplyRow } from "@legion/contracts";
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
  ["/?type=reply", true, { type: ["reply"] }],
  ["/?type=question", true, { type: ["question"] }],
  ["/?type=reply&priority=P0", true, { priority: ["P0"], type: ["reply"] }],
  ["/?type=approval&priority=none", true, { priority: ["none"], type: ["approval"] }],
  ["/?type=reply&priority=none", true, { priority: ["none"], type: ["reply"] }],
  ["/?priority=P0", true, { priority: ["P0"] }],
  ["/?type=reply&project=CORE", true, { project: ["CORE"], type: ["reply"] }],
  ["/?type=reply&project=none", true, { project: ["none"], type: ["reply"] }],
  ["/?project=CORE", true, { project: ["CORE"] }],
  ["/?urgency=high", false, { urgency: ["high"] }],
  ["/?urgency=none", true, { urgency: ["none"] }],
  ["/?urgency=high,none", true, { urgency: ["high", "none"] }],
  ["/?type=decision&urgency=high", false, { type: ["decision"], urgency: ["high"] }],
  ["/?type=reply&urgency=none", true, { type: ["reply"], urgency: ["none"] }],
  ["/?type=reply,question&priority=P0", true, { priority: ["P0"], type: ["reply", "question"] }],
  [
    "/?type=reply&priority=P0&urgency=high",
    false,
    { priority: ["P0"], type: ["reply"], urgency: ["high"] },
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
      { type: ["reply", "approval", "decision", "question", "check-in"] },
      { kind: ["reply", "agent"] },
    ],
    [
      "every type but Check-ins",
      { type: ["reply", "approval", "decision", "question"] },
      { type: ["question", "decision", "approval", "comment", "message", "agent"] },
    ],
    ["Check-ins", { type: ["check-in"] }, { type: ["check-in"] }],
    ["Question", { type: ["question"] }, { type: ["question"] }],
    ["Threads", { type: ["reply"] }, { type: ["comment", "message", "agent"] }],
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
  checkIn: replyRow("checkIn", {
    check_in: {
      id: "check-in-1",
      mark: { kind: "", since: null },
      next_due_at: null,
      state: "paused",
    },
    kind: "comment",
  }),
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
  expect(written({})).toEqual([
    "agent",
    "approval",
    "checkIn",
    "comment",
    "decision",
    "message",
    "question",
  ]);
  expect(written({ type: ["reply"] })).toEqual(["agent", "comment", "message"]);
  expect(written({ type: ["question"] })).toEqual(["question"]);
  expect(written({ type: ["check-in"] })).toEqual(["checkIn"]);
  expect(written({ type: ["approval", "decision", "question", "reply"] })).toEqual([
    "agent",
    "approval",
    "comment",
    "decision",
    "message",
    "question",
  ]);
  expect(written({ type: ["approval", "reply"] })).toEqual([
    "agent",
    "approval",
    "comment",
    "message",
  ]);
  expect(written({ priority: ["none"], type: ["reply", "decision"] })).toEqual([
    "agent",
    "comment",
    "decision",
    "message",
  ]);
  expect(written({ priority: ["P0"], type: ["reply", "decision"] })).toEqual([]);
});
