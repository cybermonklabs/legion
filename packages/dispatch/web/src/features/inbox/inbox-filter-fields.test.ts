import { expect, test } from "bun:test";

import type { MenuField, PickManyField } from "../../components/field-menu";
import { type InboxFilterInputs, inboxFilterCount, inboxFilterFields } from "./inbox-filter-fields";

const VIEWER = "reader@example.com";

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

test("only Project and Assignee draw a search line, and Answered by stands in Done alone", () => {
  const inbox = inboxFilterFields(inputs());
  expect(inbox.map((field) => field.id)).toEqual([
    "priority",
    "urgency",
    "type",
    "project",
    "assignee",
  ]);
  expect(
    inbox.map((field) => (field.kind === "many" ? (field.searchLabel ?? null) : null))
  ).toEqual([null, null, null, "Search project", "Search people"]);
  expect(inboxFilterFields(inputs({ done: true })).map((field) => field.id)).toContain(
    "answered-by"
  );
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
