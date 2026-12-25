import { expect, test } from "bun:test";

import type { Agent } from "../../api/types";
import { groupCountLabel, matchingSelection, selectionSummary, toggleMatching } from "./selection";

function agent(sessionID: string): Agent {
  return {
    capabilities: ["btw"],
    dir: `/workspaces/${sessionID}`,
    held_reason: null,
    host: "build-host",
    last_activity: null,
    last_seen: 0,
    machine_id: "build-host",
    open_asks: 0,
    roles: [],
    session_id: sessionID,
    state: "live",
    title: sessionID,
  };
}

const matching = [agent("planner"), agent("reviewer")];
const listed = [...matching, agent("tester")];

function summary(selected: string[], rows: readonly Agent[] = listed, current = true): string {
  return selectionSummary(matchingSelection(rows, matching, new Set(selected), current));
}

test("the header state reads none, some or all of the matching agents, never the rest of the selection", () => {
  const state = (selected: string[]) =>
    matchingSelection(listed, matching, new Set(selected), true).state;
  expect(state([])).toBe("none");
  expect(state(["tester", "gone"])).toBe("none");
  expect(state(["planner", "tester"])).toBe("some");
  expect(state(["planner", "reviewer"])).toBe("all");
  expect(matchingSelection(listed, [], new Set(["planner"]), true).state).toBe("none");
});

test("the header count scopes the selected count to the matching rows and names every other selected session by why it is not matching", () => {
  expect(summary([])).toBe("2 matching");
  expect(summary(["planner"])).toBe("1 of 2 matching selected");
  expect(summary(["planner", "reviewer"])).toBe("2 of 2 matching selected");
  expect(summary(["planner", "tester"])).toBe(
    "1 of 2 matching selected · 1 more selected outside the filter"
  );
  expect(summary(["tester"])).toBe("2 matching · 1 selected outside the filter");
  expect(summary(["planner", "reviewer", "gone"], matching)).toBe(
    "2 of 2 matching selected · 1 more selected, no longer listed"
  );
  expect(summary(["gone"], matching)).toBe("2 matching · 1 selected, no longer listed");
  expect(summary(["planner", "tester", "gone"])).toBe(
    "1 of 2 matching selected · 1 more selected outside the filter · 1 more selected, no longer listed"
  );
});

test("a selected session missing from a current list is no longer listed, and one missing from a list that is not current is of unknown state", () => {
  expect(summary(["planner", "gone"])).toBe(
    "1 of 2 matching selected · 1 more selected, no longer listed"
  );
  const unknown = summary(["planner", "gone"], listed, false);
  expect(unknown).toBe("1 of 2 matching selected · 1 more selected, state unknown");
  expect(unknown).not.toContain("no longer listed");
  expect(summary(["gone"], listed, false)).toBe("2 matching · 1 selected, state unknown");
  expect(summary(["planner", "tester", "gone"], listed, false)).toBe(
    "1 of 2 matching selected · 1 more selected outside the filter · 1 more selected, state unknown"
  );
  const selection = matchingSelection(listed, matching, new Set(["planner", "gone"]), false);
  expect(selection.selectedGone).toBe(0);
  expect(selection.selectedUnknown).toBe(1);
});

test("a group's count says how many rows it holds and, once any is selected, how many", () => {
  expect(groupCountLabel(matching, new Set(["tester"]))).toBe("(2)");
  expect(groupCountLabel(matching, new Set(["reviewer", "tester"]))).toBe("(2, 1 selected)");
});

test("the header toggle adds every matching agent unless all are selected, then removes them, and leaves the rest of the selection alone", () => {
  const all = toggleMatching(matching, new Set(["planner", "tester"]));
  expect([...all].sort()).toEqual(["planner", "reviewer", "tester"]);
  expect([...toggleMatching(matching, all)]).toEqual(["tester"]);
});
