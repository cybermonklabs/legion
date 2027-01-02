import { expect, test } from "bun:test";

import type { MyAnswerRow, MyReplyThreadRow } from "@legion/contracts";
import type { MeInboxEntry } from "@legion/contracts/dispatch-api-v2";
import { inboxAsksOf, inboxThreadsOf } from "../../api/inbox-one-read";
import type { MenuField, PickManyField } from "../../components/field-menu";
import { replyRow } from "../threads/replies-fixture";
import { answerEntry, answeredAsk } from "./done-fixture";
import { inFieldFilter } from "./grouping";
import {
  appliedFilters,
  type InboxFilterInputs,
  inboxFilterCount,
  inboxFilterFields,
  labelsKnown,
} from "./inbox-filter-fields";
import { issueAsk } from "./inbox-fixture";
import { type InboxListRow, rowId } from "./list-row";

const VIEWER = "reader@example.com";

const COUNTS = { asks_waiting: 0, by_type: {}, needs_you: 0, threads_unread: 0 };

function labeled(labels: readonly string[] | undefined) {
  return labels === undefined ? {} : { labels: [...labels] };
}

function askRow(id: string, labels?: readonly string[]): InboxListRow {
  const ask = issueAsk({ id, issue_key: `CORE-${id}` });
  const entry = {
    ask: ask as unknown as MeInboxEntry["ask"],
    at: ask.created_at,
    kind: "ask",
    type: "question",
    ...labeled(labels),
  } as MeInboxEntry;
  const [read] = inboxAsksOf({ counts: COUNTS, items: [entry] });
  if (read === undefined) throw new Error(`no ask ${id}`);
  return { ask: read, kind: "ask" };
}

function threadRow(
  id: string,
  labels?: readonly string[],
  overrides: Partial<MyReplyThreadRow> = {}
): InboxListRow {
  const thread: MyReplyThreadRow = replyRow(id, overrides);
  const entry = {
    at: "2026-10-11T00:00:00Z",
    kind: "thread",
    thread: thread as unknown as MeInboxEntry["thread"],
    type: "thread",
    ...labeled(labels),
  } as MeInboxEntry;
  const [read] =
    inboxThreadsOf({ answer: { counts: COUNTS, items: [entry] }, asOf: "" }).rows ?? [];
  if (read === undefined) throw new Error(`no thread ${id}`);
  return { kind: "thread", thread: read };
}

function inputs(more: Partial<InboxFilterInputs> = {}): InboxFilterInputs {
  return {
    agent: undefined,
    answeredByChosen: [],
    answersCounted: true,
    candidates: [],
    chooseAnsweredBy: () => undefined,
    chooseAssignees: () => undefined,
    chooseField: () => undefined,
    counted: true,
    done: false,
    filters: {},
    labels: true,
    rowsRead: { failed: false, more: false, reading: false },
    selection: [VIEWER],
    viewer: VIEWER,
    waitingOn: VIEWER,
    ...more,
  };
}

function many(fields: readonly MenuField[], id: string): PickManyField {
  const field = fields.find((each) => each.id === id);
  if (field?.kind !== "many") throw new Error(`no field ${id}`);
  return field;
}

test.each([
  ["nothing narrowed", {}, 0],
  ["everyone", { assignees: [] }, 1],
  ["one person", { assignees: ["ana@example.com"] }, 1],
  ["two people", { assignees: ["ana@example.com", "unassigned"] }, 2],
  ["the agent", { agent: "session-1" }, 1],
  [
    "two values of one field and one of another",
    { filters: { priority: ["P0", "P1"], type: ["question"] } },
    3,
  ],
  ["Done's Answered by", { answeredByChosen: ["agent", "you"] as const }, 2],
  ["two labels", { filters: { label: ["Frontend", "ops"] } }, 2],
  [
    "every narrowing at once",
    {
      agent: "session-1",
      answeredByChosen: ["agent"] as const,
      assignees: [],
      filters: { project: ["ALPHA"] },
    },
    4,
  ],
] as const)("Filter counts one for each chip the bar drew before: %s", (_, given, count) => {
  expect(
    inboxFilterCount({
      agent: undefined,
      answeredByChosen: [],
      assignees: undefined,
      filters: {},
      ...given,
    })
  ).toBe(count);
});

test.each([
  [[VIEWER], "You"],
  [[], "Everyone"],
  [["unassigned"], "Unassigned"],
  [["ana@example.com"], "ana@example.com"],
  [[VIEWER, "ana@example.com"], "You +1"],
  [["ana@example.com", "unassigned", "bo@example.com"], "3 people"],
] as const)("Assignee's row says %j as %s", (selection, words) => {
  expect(many(inboxFilterFields(inputs({ selection })), "assignee").value).toBe(words);
});

test("only Project, Labels and Assignee draw a search line, and Answered by stands in Done alone", () => {
  const inbox = inboxFilterFields(inputs());
  expect(inbox.map((field) => field.id)).toEqual([
    "priority",
    "urgency",
    "type",
    "project",
    "label",
    "assignee",
  ]);
  expect(
    inbox.map((field) => (field.kind === "many" ? (field.searchLabel ?? null) : null))
  ).toEqual([null, null, null, "Search project", "Search labels", "Search people"]);
  const done = inboxFilterFields(inputs({ done: true, labels: false })).map((field) => field.id);
  expect(done).toContain("answered-by");
  expect(done).not.toContain("label");
});

const CHECK_IN = threadRow("k1", ["Ops", "frontend"], {
  check_in: {
    id: "check-in-1",
    mark: { kind: "", since: null },
    next_due_at: null,
    state: "paused",
  },
});

const LABELED = [
  askRow("1", ["Frontend", "ops"]),
  askRow("2", ["frontend", "Backend"]),
  threadRow("t1", ["Backend"]),
  askRow("3", []),
  askRow("4", ["none"]),
  CHECK_IN,
];

function labelField(filters: InboxFilterInputs["filters"] = {}): PickManyField {
  return many(inboxFilterFields(inputs({ candidates: LABELED, filters, selection: [] })), "label");
}

const countsOf = (field: PickManyField) =>
  field.options.map((option) => [option, field.optionDetail?.(option)]);

test("Labels lists each label of the rows once as first spelled, with no choice for none", () => {
  const field = labelField();
  expect(field).toMatchObject({
    emptyMessage: "No labels yet.",
    label: "Labels",
    name: "Filter by label",
    searchLabel: "Search labels",
  });
  expect(field.options).toEqual(["Backend", "Frontend", "none", "ops"]);
  expect(field.options.map((option) => field.optionLabel?.(option))).toEqual([
    "Backend",
    "Frontend",
    "none",
    "ops",
  ]);
  expect(countsOf(field)).toEqual([
    ["Backend", "2"],
    ["Frontend", "3"],
    ["none", "1"],
    ["ops", "2"],
  ]);
});

test("a picked label counts and keeps the rows carrying every picked label, whatever the case", () => {
  const field = labelField({ label: ["FRONTEND"] });
  expect(field.options).toEqual(["Backend", "Frontend", "none", "ops"]);
  expect(field.selected).toEqual(["Frontend"]);
  expect(countsOf(field)).toEqual([
    ["Backend", "1"],
    ["Frontend", "3"],
    ["none", "0"],
    ["ops", "2"],
  ]);
  const kept = (chosen: readonly string[]) =>
    LABELED.filter((row) => inFieldFilter(row, "label", chosen, VIEWER)).map(rowId);
  expect(kept(["frontend", "BACKEND"])).toEqual(["2"]);
  expect(kept(["Backend"])).toEqual(["2", "reply:t1"]);
  expect(kept(["OPS", "Frontend"])).toEqual(["1", rowId(CHECK_IN)]);
  expect(kept(["none"])).toEqual(["4"]);
  expect(kept([])).toEqual(["1", "2", "reply:t1", "3", "4", rowId(CHECK_IN)]);
});

test("Labels stands only where the rows carry labels, and a label elsewhere narrows nothing", () => {
  const older = { ask: issueAsk({ id: "old" }), kind: "ask" } as const;
  expect(labelsKnown([])).toBe(true);
  expect(labelsKnown([askRow("5", [])])).toBe(true);
  expect(labelsKnown([older])).toBe(false);
  expect(labelsKnown(LABELED)).toBe(true);
  const answered = (entry: MyAnswerRow): InboxListRow => ({
    answered: answeredAsk([entry]),
    kind: "answered",
  });
  const labeledAnswer = { ...answerEntry(), labels: ["Frontend"] } as MyAnswerRow;
  expect(labelsKnown([answered(answerEntry())])).toBe(false);
  expect(labelsKnown([answered(labeledAnswer)])).toBe(true);
  const filters = { label: ["Frontend"], priority: ["P1"] };
  expect(appliedFilters(filters, true)).toBe(filters);
  expect(appliedFilters(filters, false)).toEqual({ priority: ["P1"] });
  expect(
    inboxFilterFields(inputs({ filters, labels: false })).map((field) => field.id)
  ).not.toContain("label");
});

test("the agent narrowing is a row with its remove, then its live link, before every field", () => {
  let removed = 0;
  const [agent, live] = inboxFilterFields(
    inputs({ agent: { id: "session-1", remove: () => (removed += 1), title: "Night planner" } })
  );
  expect(agent).toMatchObject({
    kind: "remove",
    label: "Agent",
    name: "Remove Asks from Night planner filter",
    value: "Night planner",
  });
  expect(live).toMatchObject({
    kind: "link",
    name: "Open live conversation with Night planner",
    value: "Live conversation",
  });
  if (agent?.kind === "remove") agent.onRemove();
  expect(removed).toBe(1);
});
