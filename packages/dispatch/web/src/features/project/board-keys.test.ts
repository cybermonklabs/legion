import { expect, test } from "bun:test";

import type { IssueSummary } from "../../api/types";
import { announceMove, focusTarget, keyboardMove, placesIn } from "./board-keys";
import {
  groupIssuesByStatus,
  type IssueStatus,
  moveIssue,
  moveIssueToLane,
  type PriorityLane,
} from "./board-model";

function issue(key: string, status: IssueStatus, priority: PriorityLane = null): IssueSummary {
  return {
    advances: [],
    advances_revision: 0,
    route: null,
    repo: null,
    resolved_repo: null,
    due_date: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    key,
    labels: [],
    last_seq: 1,
    open_asks: 0,
    progress: { tasks: null, children: null },
    parent: null,
    blocked_by: [],
    needs: [],
    primary_artifact_id: "artifact-1",
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    priority,
    priority_from: null,
    resolved_priority: priority,
    rank: "U",
    status,
    title: key,
    updated_at: "2026-09-15T00:00:00Z",
    closed_at: status === "done" ? "2026-09-15T00:00:00Z" : null,
    created_by: null,
    created_at: "2026-09-15T00:00:00Z",
  };
}

// Todo: Alpha, Bravo, Charlie; In progress: Delta; Retro: Echo, Foxtrot; everything else empty.
const columns = groupIssuesByStatus([
  issue("Alpha", "todo"),
  issue("Bravo", "todo"),
  issue("Charlie", "todo"),
  issue("Delta", "in_progress"),
  issue("Echo", "retro"),
  issue("Foxtrot", "retro"),
]);
const rails = (status: IssueStatus) => status === "icebox" || status === "done";
const none = () => false;

test("j and k rove within a column and clamp at both ends", () => {
  expect(focusTarget(columns, rails, { status: "todo", index: 0 }, "j")).toEqual({
    status: "todo",
    index: 1,
  });
  expect(focusTarget(columns, rails, { status: "todo", index: 2 }, "j")).toEqual({
    status: "todo",
    index: 2,
  });
  expect(focusTarget(columns, rails, { status: "todo", index: 1 }, "k")).toEqual({
    status: "todo",
    index: 0,
  });
  expect(focusTarget(columns, rails, { status: "todo", index: 0 }, "k")).toEqual({
    status: "todo",
    index: 0,
  });
  // A focused empty column stays the column.
  expect(focusTarget(columns, rails, { status: "testing", index: null }, "j")).toEqual({
    status: "testing",
    index: null,
  });
});

test("h and l step to the adjacent status, clamping the index into a shorter column", () => {
  expect(focusTarget(columns, rails, { status: "todo", index: 2 }, "l")).toEqual({
    status: "in_progress",
    index: 0,
  });
  expect(focusTarget(columns, rails, { status: "in_progress", index: 0 }, "h")).toEqual({
    status: "todo",
    index: 0,
  });
});

test("h and l land on an empty column or a collapsed rail itself, and stay at the board's ends", () => {
  expect(focusTarget(columns, rails, { status: "in_progress", index: 0 }, "l")).toEqual({
    status: "testing",
    index: null,
  });
  expect(focusTarget(columns, rails, { status: "testing", index: null }, "l")).toEqual({
    status: "needs_review",
    index: null,
  });
  // From a column into a non-empty one: index null lands on the first card.
  expect(focusTarget(columns, rails, { status: "needs_review", index: null }, "l")).toEqual({
    status: "retro",
    index: 0,
  });
  // Done is collapsed: the rail, never a card, even though it would hold cards when expanded.
  const withDone = groupIssuesByStatus([issue("Golf", "done"), issue("Hotel", "retro")]);
  expect(focusTarget(withDone, rails, { status: "retro", index: 0 }, "l")).toEqual({
    status: "done",
    index: null,
  });
  expect(focusTarget(withDone, none, { status: "retro", index: 0 }, "l")).toEqual({
    status: "done",
    index: 0,
  });
  expect(focusTarget(columns, rails, { status: "done", index: null }, "l")).toEqual({
    status: "done",
    index: null,
  });
  expect(focusTarget(columns, rails, { status: "triage", index: null }, "h")).toEqual({
    status: "triage",
    index: null,
  });
});

test("with nothing focused, j/l pick the first card and k/h the last, skipping collapsed rails", () => {
  expect(focusTarget(columns, rails, null, "j")).toEqual({ status: "todo", index: 0 });
  expect(focusTarget(columns, rails, null, "l")).toEqual({ status: "todo", index: 0 });
  expect(focusTarget(columns, rails, null, "k")).toEqual({ status: "retro", index: 1 });
  expect(focusTarget(columns, rails, null, "h")).toEqual({ status: "retro", index: 1 });
  // A card in a collapsed rail is not focusable; the edges expanded, it is the last card.
  const doneOnly = groupIssuesByStatus([issue("Golf", "done"), issue("India", "icebox")]);
  expect(focusTarget(doneOnly, rails, null, "j")).toEqual({ status: "triage", index: null });
  expect(focusTarget(doneOnly, rails, null, "k")).toEqual({ status: "done", index: null });
  expect(focusTarget(doneOnly, none, null, "j")).toEqual({ status: "icebox", index: 0 });
  expect(focusTarget(doneOnly, none, null, "k")).toEqual({ status: "done", index: 0 });
});

test("keyboardMove down/up use moveIssue's insertion index (the column without the card) and stop at the ends", () => {
  expect(keyboardMove(columns, "Alpha", "down")).toEqual({ status: "todo", insertionIndex: 1 });
  expect(keyboardMove(columns, "Bravo", "down")).toEqual({ status: "todo", insertionIndex: 2 });
  expect(keyboardMove(columns, "Charlie", "down")).toBeUndefined();
  expect(keyboardMove(columns, "Bravo", "up")).toEqual({ status: "todo", insertionIndex: 0 });
  expect(keyboardMove(columns, "Alpha", "up")).toBeUndefined();
  expect(keyboardMove(columns, "Zulu", "down")).toBeUndefined();
});

test("keyboardMove prev/next target the top of the adjacent status, Done and Triage included, and stop at the ends", () => {
  expect(keyboardMove(columns, "Bravo", "next")).toEqual({
    status: "in_progress",
    insertionIndex: 0,
  });
  expect(keyboardMove(columns, "Echo", "next")).toEqual({ status: "done", insertionIndex: 0 });
  expect(keyboardMove(columns, "Delta", "prev")).toEqual({ status: "todo", insertionIndex: 0 });
  const withTriage = groupIssuesByStatus([issue("Golf", "triage"), issue("Hotel", "done")]);
  expect(keyboardMove(withTriage, "Golf", "prev")).toBeUndefined();
  expect(keyboardMove(withTriage, "Hotel", "next")).toBeUndefined();
  expect(keyboardMove(withTriage, "Hotel", "prev")).toEqual({ status: "retro", insertionIndex: 0 });
});

test("announceMove names the card, the column and its position, or that Done closed it", () => {
  expect(announceMove("CORE-12", "todo", 2, 5)).toBe("CORE-12 → Todo, position 2 of 5");
  expect(announceMove("CORE-12", "in_progress", 1, 2)).toBe(
    "CORE-12 → In progress, position 1 of 2"
  );
  expect(announceMove("CORE-12", "done", 1, 1)).toBe("CORE-12 → Done, closed");
});

test("placesIn lists a single top slot for an empty cell, flat or in a swimlane", () => {
  const moving = issue("Alpha", "todo", 3);
  expect(placesIn([moving], moving, "testing", undefined, rails)).toEqual([
    { insertionIndex: 0, label: "Move Alpha to top of Testing" },
  ]);
  expect(placesIn([moving], moving, "testing", 0, rails)).toEqual([
    { insertionIndex: 0, label: "Move Alpha to top of P0, Testing" },
  ]);
  expect(placesIn([moving], moving, "testing", null, rails)).toEqual([
    { insertionIndex: 0, label: "Move Alpha to top of No priority, Testing" },
  ]);
});

test("placesIn lists top and after each card in an occupied destination cell", () => {
  const visible = [
    issue("Alpha", "todo", 3),
    issue("Bravo", "todo", 3),
    issue("Delta", "needs_review", 0),
    issue("Foxtrot", "needs_review", 0),
  ];
  const moving = visible[0] as IssueSummary;
  expect(placesIn(visible, moving, "needs_review", undefined, rails)).toEqual([
    { insertionIndex: 0, label: "Move Alpha to top of Needs review" },
    { insertionIndex: 1, label: "Move Alpha after Delta in Needs review" },
    { insertionIndex: 2, label: "Move Alpha after Foxtrot in Needs review" },
  ]);
  expect(placesIn(visible, moving, "needs_review", 0, rails)).toEqual([
    { insertionIndex: 0, label: "Move Alpha to top of P0, Needs review" },
    { insertionIndex: 1, label: "Move Alpha after Delta in P0, Needs review" },
    { insertionIndex: 2, label: "Move Alpha after Foxtrot in P0, Needs review" },
  ]);
});

test("placesIn excludes the moving card from its own cell and keeps its no-op slot", () => {
  const visible = [issue("Alpha", "todo"), issue("Bravo", "todo"), issue("Charlie", "todo")];
  const bravo = visible[1] as IssueSummary;
  expect(placesIn(visible, bravo, "todo", undefined, rails)).toEqual([
    { insertionIndex: 0, label: "Move Bravo to top of Todo" },
    { insertionIndex: 1, label: "Move Bravo after Alpha in Todo" },
    { insertionIndex: 2, label: "Move Bravo after Charlie in Todo" },
  ]);
  // Slot 1 is Bravo's own current position: moveIssue marks it undefined (held in the menu).
  expect(moveIssue(visible, "Bravo", "todo", 1)).toBeUndefined();
  expect(moveIssue(visible, "Bravo", "todo", 0)).toBeDefined();
  expect(moveIssue(visible, "Bravo", "todo", 2)).toBeDefined();
});

test("placesIn offers a single append slot for a collapsed rail, flat or lane-scoped", () => {
  const visible = [
    issue("Alpha", "in_progress", 3),
    issue("Golf", "done", 0),
    issue("Hotel", "done", 3),
  ];
  const alpha = visible[0] as IssueSummary;
  expect(placesIn(visible, alpha, "done", undefined, rails)).toEqual([
    { insertionIndex: 2, label: "Move Alpha to Done" },
  ]);
  expect(placesIn(visible, alpha, "done", 0, rails)).toEqual([
    { insertionIndex: 1, label: "Move Alpha to P0, Done" },
  ]);
  expect(placesIn([alpha], alpha, "done", 0, rails)).toEqual([
    { insertionIndex: 0, label: "Move Alpha to P0, Done" },
  ]);
});

test("placesIn excludes hidden cards when given the filtered visible list", () => {
  const all = [
    issue("Alpha", "todo"),
    issue("Bravo", "todo"),
    issue("Charlie", "todo"),
    issue("Delta", "in_progress"),
  ];
  const isVisible = (entry: IssueSummary) => entry.key !== "Bravo";
  const visible = all.filter(isVisible);
  const delta = all[3] as IssueSummary;
  expect(placesIn(visible, delta, "todo", undefined, rails)).toEqual([
    { insertionIndex: 0, label: "Move Delta to top of Todo" },
    { insertionIndex: 1, label: "Move Delta after Alpha in Todo" },
    { insertionIndex: 2, label: "Move Delta after Charlie in Todo" },
  ]);
});

test("placesIn lists the interleaved-lane cell of E12 where after-A is still a real rank move", () => {
  const list = [issue("A", "todo", 3), issue("X", "todo", 0), issue("B", "todo", 3)];
  const b = list[2] as IssueSummary;
  expect(placesIn(list, b, "todo", 3, rails)).toEqual([
    { insertionIndex: 0, label: "Move B to top of P3, Todo" },
    { insertionIndex: 1, label: "Move B after A in P3, Todo" },
  ]);
  const moved = moveIssueToLane(list, "B", "todo", 3, 1);
  expect(moved?.input).toEqual({ rank: { after: "A" } });
  expect(moved?.issues.map((entry) => entry.key)).toEqual(["A", "B", "X"]);
});
