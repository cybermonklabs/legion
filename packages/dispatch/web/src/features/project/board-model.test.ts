import { expect, test } from "bun:test";

import shownValues from "../../../../../contracts/fixtures/shown-values.json";
import type { IssueSummary } from "../../api/types";
import {
  dropTarget,
  groupIssuesByLane,
  groupIssuesByStatus,
  issueStatuses,
  laneColumnId,
  laneDropTarget,
  laneFromKey,
  laneKey,
  laneLabel,
  moveIssue,
  moveIssueToLane,
  priorityLanes,
  rankInputForInsertion,
  statusText,
} from "./board-model";

function issue(overrides: Partial<IssueSummary> = {}): IssueSummary {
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
    key: "CORE-1",
    project: "CORE",
    title: "Core work",
    status: "todo",
    priority: null,
    resolved_priority: overrides.priority ?? null,
    priority_from: null,
    rank: "U",
    labels: [],
    parent: null,
    blocked_by: [],
    needs: [],
    primary_artifact_id: "artifact-1",
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    updated_at: "2026-09-12T00:00:00Z",
    closed_at: overrides.status === "done" ? "2026-09-12T00:00:00Z" : null,
    created_by: null,
    created_at: "2026-09-12T00:00:00Z",
    last_seq: 1,
    open_asks: 0,
    progress: { tasks: null, children: null },
    ...overrides,
  };
}

test("groups issues by lifecycle, keeping each column in the list's (rank) order", () => {
  const columns = groupIssuesByStatus([
    issue({ key: "CORE-1", status: "triage", rank: "U" }),
    issue({ key: "CORE-2", status: "todo", rank: "f" }),
    issue({ key: "CORE-3", status: "todo", rank: "k" }),
  ]);

  expect(columns.map((column) => column.status)).toEqual([
    "triage",
    "icebox",
    "backlog",
    "todo",
    "in_progress",
    "testing",
    "needs_review",
    "retro",
    "done",
  ]);
  expect(
    columns.find((column) => column.status === "todo")?.issues.map((item) => item.key)
  ).toEqual(["CORE-2", "CORE-3"]);
});

test("keeps an optimistic reorder in place instead of re-sorting the column by stale rank", () => {
  // After a drag the moved card still carries its old rank until the server answers; the
  // column must show it where it was dropped, not snap it back until the refetch.
  const columns = groupIssuesByStatus([
    issue({ key: "CORE-2", rank: "k" }),
    issue({ key: "CORE-1", rank: "U" }),
  ]);

  expect(
    columns.find((column) => column.status === "todo")?.issues.map((item) => item.key)
  ).toEqual(["CORE-2", "CORE-1"]);
});

test("derives before and after keys from the final insertion position", () => {
  const issues = [
    issue({ key: "CORE-1", rank: "F" }),
    issue({ key: "CORE-2", rank: "U" }),
    issue({ key: "CORE-3", rank: "k" }),
  ];

  expect(rankInputForInsertion(issues, 0)).toEqual({ before: "CORE-1" });
  expect(rankInputForInsertion(issues, 1)).toEqual({ after: "CORE-1", before: "CORE-2" });
  expect(rankInputForInsertion(issues, 3)).toEqual({ after: "CORE-3" });
  expect(rankInputForInsertion([], 0)).toEqual({});
});

const board = [
  issue({ key: "CORE-1", status: "todo", rank: "F" }),
  issue({ key: "CORE-2", status: "todo", rank: "U" }),
  issue({ key: "CORE-3", status: "todo", rank: "k" }),
  issue({ key: "CORE-4", status: "in_progress", rank: "p" }),
  issue({ key: "CORE-5", status: "done", rank: "z" }),
];

test("a drop onto a card in the same column lands on that card's position in either direction", () => {
  // Down one card: CORE-1 over CORE-2 ends up below CORE-2 (dnd-kit's arrayMove semantics).
  expect(dropTarget(board, "CORE-1", "CORE-2")).toEqual({ status: "todo", insertionIndex: 1 });
  // Down two cards lands at the bottom.
  expect(dropTarget(board, "CORE-1", "CORE-3")).toEqual({ status: "todo", insertionIndex: 2 });
  // Up: CORE-3 over CORE-1 lands on top.
  expect(dropTarget(board, "CORE-3", "CORE-1")).toEqual({ status: "todo", insertionIndex: 0 });
});

test("a drop onto another column's card lands above it; onto the column itself appends", () => {
  expect(dropTarget(board, "CORE-1", "CORE-4")).toEqual({
    status: "in_progress",
    insertionIndex: 0,
  });
  expect(dropTarget(board, "CORE-1", "status:in_progress")).toEqual({
    status: "in_progress",
    insertionIndex: 1,
  });
  // A collapsed Done rail is the `status:done` droppable: the card is appended after the
  // column's existing cards.
  expect(dropTarget(board, "CORE-4", "status:done")).toEqual({ status: "done", insertionIndex: 1 });
  expect(dropTarget(board, "CORE-4", "status:icebox")).toEqual({
    status: "icebox",
    insertionIndex: 0,
  });
});

test("a drop onto itself, an unknown target or an unknown card is not a move", () => {
  expect(dropTarget(board, "CORE-1", "CORE-1")).toBeUndefined();
  expect(dropTarget(board, "CORE-1", "status:nowhere")).toBeUndefined();
  expect(dropTarget(board, "CORE-9", "CORE-1")).toBeUndefined();
});

test("moveIssue places the card optimistically and names the visible neighbours", () => {
  const down = moveIssue(board, "CORE-1", "todo", 2);
  expect(down?.issues.map((item) => item.key)).toEqual([
    "CORE-2",
    "CORE-3",
    "CORE-1",
    "CORE-4",
    "CORE-5",
  ]);
  expect(down?.input).toEqual({ rank: { after: "CORE-3" } });

  const across = moveIssue(board, "CORE-3", "in_progress", 0);
  expect(across?.issues.map((item) => `${item.key}:${item.status}`)).toEqual([
    "CORE-1:todo",
    "CORE-2:todo",
    "CORE-3:in_progress",
    "CORE-4:in_progress",
    "CORE-5:done",
  ]);
  expect(across?.input).toEqual({ status: "in_progress", rank: { before: "CORE-4" } });

  // Into an empty column: no neighbours, the server appends at the project's last rank.
  expect(moveIssue(board, "CORE-5", "icebox", 0)?.input).toEqual({
    status: "icebox",
    rank: {},
  });
});

test("moveIssue is a no-op when the card would stay where it is", () => {
  expect(moveIssue(board, "CORE-1", "todo", 0)).toBeUndefined();
  expect(moveIssue(board, "CORE-3", "todo", 2)).toBeUndefined();
  expect(moveIssue(board, "CORE-9", "todo", 0)).toBeUndefined();
});

// Todo holds Alpha < Bravo < Charlie < Delta by rank; the filter hides Bravo.
const filteredBoard = [
  issue({ key: "CORE-1", status: "todo", rank: "a" }),
  issue({ key: "CORE-2", status: "todo", rank: "b" }),
  issue({ key: "CORE-3", status: "todo", rank: "c" }),
  issue({ key: "CORE-4", status: "todo", rank: "d" }),
  issue({ key: "CORE-5", status: "in_progress", rank: "e" }),
];
const hidesBravo = (candidate: IssueSummary) => candidate.key !== "CORE-2";

test("moveIssue under a filter names visible neighbours and keeps hidden issues in the cache", () => {
  // Visible Todo is [CORE-1, CORE-3, CORE-4]; CORE-4 dropped above CORE-3 is visible index 1.
  const moved = moveIssue(filteredBoard, "CORE-4", "todo", 1, hidesBravo);
  // The PATCH names the visible cards around the drop, not the hidden CORE-2.
  expect(moved?.input).toEqual({ rank: { after: "CORE-1", before: "CORE-3" } });
  // The optimistic list keeps the hidden card: visible order is 1, 4, 3 and CORE-2 stays put.
  expect(moved?.issues.map((item) => item.key)).toEqual([
    "CORE-1",
    "CORE-2",
    "CORE-4",
    "CORE-3",
    "CORE-5",
  ]);
});

test("moveIssue appended after the last visible card lands before nothing and after it", () => {
  // Visible Todo without CORE-1 is [CORE-3, CORE-4]; index 2 appends after CORE-4.
  const moved = moveIssue(filteredBoard, "CORE-1", "todo", 2, hidesBravo);
  expect(moved?.input).toEqual({ rank: { after: "CORE-4" } });
  expect(moved?.issues.map((item) => item.key)).toEqual([
    "CORE-2",
    "CORE-3",
    "CORE-4",
    "CORE-1",
    "CORE-5",
  ]);
});

test("moveIssue into a column whose only cards are hidden appends with no neighbours", () => {
  const moved = moveIssue(
    filteredBoard,
    "CORE-5",
    "todo",
    0,
    (candidate) => candidate.key === "CORE-5"
  );
  expect(moved?.input).toEqual({ status: "todo", rank: {} });
  // The hidden column keeps its order; the moved card lands at its end.
  expect(moved?.issues.map((item) => item.key)).toEqual([
    "CORE-1",
    "CORE-2",
    "CORE-3",
    "CORE-4",
    "CORE-5",
  ]);
});

test("groupIssuesByLane splits by priority (P0-P3, then no priority), each lane split by status", () => {
  const lanes = groupIssuesByLane([
    issue({ key: "CORE-1", priority: 0, status: "todo", rank: "a" }),
    issue({ key: "CORE-2", priority: null, status: "todo", rank: "b" }),
    issue({ key: "CORE-3", priority: 0, status: "in_progress", rank: "c" }),
    issue({ key: "CORE-4", priority: 3, status: "todo", rank: "d" }),
  ]);
  expect(lanes.map((entry) => entry.lane)).toEqual([0, 1, 2, 3, null]);
  const p0 = lanes.find((entry) => entry.lane === 0);
  expect(p0?.columns.find((column) => column.status === "todo")?.issues.map((i) => i.key)).toEqual([
    "CORE-1",
  ]);
  expect(
    p0?.columns.find((column) => column.status === "in_progress")?.issues.map((i) => i.key)
  ).toEqual(["CORE-3"]);
  const noPriority = lanes.find((entry) => entry.lane === null);
  expect(
    noPriority?.columns.find((column) => column.status === "todo")?.issues.map((i) => i.key)
  ).toEqual(["CORE-2"]);
});

test("laneLabel, laneKey and laneFromKey round-trip every priority lane", () => {
  expect(priorityLanes.map(laneLabel)).toEqual(["P0", "P1", "P2", "P3", "No priority"]);
  for (const lane of priorityLanes) {
    expect(laneFromKey(laneKey(lane))).toBe(lane);
  }
  expect(laneFromKey("nonsense")).toBeUndefined();
});

test("laneColumnId round-trips through laneDropTarget as a cell id", () => {
  const cell = [
    issue({ key: "CORE-1", priority: 0, status: "todo", rank: "a" }),
    issue({ key: "CORE-2", priority: 0, status: "todo", rank: "b" }),
    issue({ key: "CORE-3", priority: null, status: "todo", rank: "c" }),
  ];
  // Appending onto an empty P3/todo cell: no neighbours in that cell even though todo has cards
  // in other lanes.
  expect(laneDropTarget(cell, "CORE-3", laneColumnId("todo", 3))).toEqual({
    status: "todo",
    lane: 3,
    insertionIndex: 0,
  });
  // Onto the P0/todo cell's own id: appends after its two cards.
  expect(laneDropTarget(cell, "CORE-3", laneColumnId("todo", 0))).toEqual({
    status: "todo",
    lane: 0,
    insertionIndex: 2,
  });
});

test("laneDropTarget onto a card takes that card's own status and priority as the target cell", () => {
  const cell = [
    issue({ key: "CORE-1", priority: 0, status: "todo", rank: "a" }),
    issue({ key: "CORE-2", priority: 0, status: "todo", rank: "b" }),
    issue({ key: "CORE-3", priority: 3, status: "todo", rank: "c" }),
  ];
  // CORE-3 (P3) dropped onto CORE-2 (P0) lands in the P0 lane at CORE-2's position.
  expect(laneDropTarget(cell, "CORE-3", "CORE-2")).toEqual({
    status: "todo",
    lane: 0,
    insertionIndex: 1,
  });
});

test("laneDropTarget onto itself, an unknown cell id or an unknown card is not a move", () => {
  const cell = [issue({ key: "CORE-1", priority: 0, status: "todo" })];
  expect(laneDropTarget(cell, "CORE-1", "CORE-1")).toBeUndefined();
  expect(laneDropTarget(cell, "CORE-1", "status:todo")).toBeUndefined();
  expect(laneDropTarget(cell, "CORE-1", laneColumnId("nowhere" as never, 0))).toBeUndefined();
  expect(laneDropTarget(cell, "CORE-9", "CORE-1")).toBeUndefined();
});

const laneBoard = [
  issue({ key: "CORE-1", priority: 0, status: "todo", rank: "a" }),
  issue({ key: "CORE-2", priority: 0, status: "todo", rank: "b" }),
  issue({ key: "CORE-3", priority: 3, status: "todo", rank: "c" }),
  issue({ key: "CORE-4", priority: null, status: "in_progress", rank: "d" }),
];

test("moveIssueToLane within one lane+status cell only sets rank", () => {
  const moved = moveIssueToLane(laneBoard, "CORE-1", "todo", 0, 1);
  expect(moved?.issues.map((item) => `${item.key}:${item.priority ?? "none"}`)).toEqual([
    "CORE-2:0",
    "CORE-1:0",
    "CORE-3:3",
    "CORE-4:none",
  ]);
  expect(moved?.input).toEqual({ rank: { after: "CORE-2" } });
});

test("moveIssueToLane into a different lane reassigns priority alongside status and rank", () => {
  // CORE-3 (P3, todo) dragged into the P0/in_progress cell, after CORE-4 (no priority) does not
  // match the P0 cell, so it lands with no neighbours.
  const moved = moveIssueToLane(laneBoard, "CORE-3", "in_progress", 0, 0);
  expect(moved?.input).toEqual({ status: "in_progress", priority: 0, rank: {} });
  expect(moved?.issues.find((item) => item.key === "CORE-3")).toMatchObject({
    priority: 0,
    status: "in_progress",
  });
});

test("moveIssueToLane is a no-op when the card would stay in the same lane and cell position", () => {
  expect(moveIssueToLane(laneBoard, "CORE-1", "todo", 0, 0)).toBeUndefined();
  expect(moveIssueToLane(laneBoard, "CORE-9", "todo", 0, 0)).toBeUndefined();
});

test("moveIssueToLane under a filter names visible neighbours within the lane+status cell", () => {
  const filtered = [
    issue({ key: "CORE-1", priority: 0, status: "todo", rank: "a" }),
    issue({ key: "CORE-2", priority: 0, status: "todo", rank: "b" }),
    issue({ key: "CORE-3", priority: 0, status: "todo", rank: "c" }),
  ];
  const hidesTwo = (candidate: IssueSummary) => candidate.key !== "CORE-2";
  const moved = moveIssueToLane(filtered, "CORE-3", "todo", 0, 1, hidesTwo);
  expect(moved?.input).toEqual({ rank: { after: "CORE-1" } });
  // CORE-2 stays in place even though it is invisible to the filter.
  expect(moved?.issues.map((item) => item.key)).toEqual(["CORE-1", "CORE-3", "CORE-2"]);
});

// packages/contracts/fixtures/shown-values.json holds the words the board and the issue page
// write for each status. The command bar's eval reads an answer's count of a status by its value
// or by these words (packages/envoy/going/eval/answer.go), and its Go test holds it to the same
// rows, so a change of a status's words fails a test until the fixture and the eval follow it.
test("the web writes each status as packages/contracts' shown-values fixture says", () => {
  const statuses = shownValues.rows.filter((row) => row.kind === "status");
  expect(statuses.map((row) => row.value)).toEqual([...issueStatuses]);
  for (const row of statuses) {
    expect(`status ${row.value}: ${statusText(String(row.value))}`).toBe(
      `status ${row.value}: ${row.shown}`
    );
  }
});

const priorityBoard = [
  issue({ key: "ACME-1", priority: 0, rank: "a" }),
  issue({
    key: "ACME-2",
    parent: "ACME-1",
    resolved_priority: 0,
    priority_from: "ACME-1",
    rank: "b",
  }),
  issue({ key: "ACME-3", priority: 2, rank: "c" }),
];

test("a drag within the resolved P0 lane changes rank but leaves the card's own priority unset", () => {
  const moved = moveIssueToLane(priorityBoard, "ACME-2", "todo", 0, 0);
  expect(moved?.input, "board rank PATCH within the P0 lane").toEqual({
    rank: { before: "ACME-1" },
  });
  expect(
    groupIssuesByLane(moved?.issues ?? [])
      .find(({ lane }) => lane === 0)
      ?.columns.find(({ status }) => status === "todo")?.issues,
    "board P0 lane keeps the inherited card ahead of its source"
  ).toEqual([priorityBoard[1], priorityBoard[0]]);
});

test("dragging an inherited P0 card to the P2 lane gives it its own P2", () => {
  const moved = moveIssueToLane(priorityBoard, "ACME-2", "todo", 2, 0);
  expect(moved?.input, "board drag to P2 PATCH").toEqual({
    priority: 2,
    rank: { before: "ACME-3" },
  });
  expect(
    moved?.issues.find(({ key }) => key === "ACME-2"),
    "board's optimistic P2 card no longer inherits"
  ).toMatchObject({ priority: 2, resolved_priority: 2, priority_from: null });
});

// ACME-2 has no own priority to clear, so a drag to No priority would leave it in the P0 lane at
// a rank taken from the No priority cell: the move is refused, in its own column and in another.
test("dragging an inherited P0 card to No priority moves nothing", () => {
  expect(
    moveIssueToLane(priorityBoard, "ACME-2", "todo", null, 0),
    "board drag to No priority, same status"
  ).toBeUndefined();
  expect(
    moveIssueToLane(priorityBoard, "ACME-2", "in_progress", null, 0),
    "board drag to No priority, another status"
  ).toBeUndefined();
});

/** The keys of the `lane`+`todo` cell of `issues` as the board groups them. */
function todoCellKeys(issues: readonly IssueSummary[], lane: number | null): string[] | undefined {
  return groupIssuesByLane(issues)
    .find((entry) => entry.lane === lane)
    ?.columns.find(({ status }) => status === "todo")
    ?.issues.map(({ key }) => key);
}

// ACME-3 is a root, so once its own P2 is cleared it inherits nothing: its card moves to No
// priority before Dispatch answers, as it did before an issue could inherit a priority.
test("dragging an own P2 root to No priority moves it at once", () => {
  const moved = moveIssueToLane(priorityBoard, "ACME-3", "todo", null, 0);
  expect(moved?.input, "board drag to No priority PATCH").toEqual({ priority: null, rank: {} });
  expect(
    moved?.issues.find(({ key }) => key === "ACME-3"),
    "board's optimistic root with no priority"
  ).toMatchObject({ priority: null, priority_from: null, resolved_priority: null });
  expect(todoCellKeys(moved?.issues ?? [], null), "board No priority lane").toEqual(["ACME-3"]);
  expect(todoCellKeys(moved?.issues ?? [], 2), "board P2 lane").toEqual([]);
});

// ACME-4 is under the P0 ACME-1, so once its own P2 is cleared it takes what Dispatch resolves
// for it: until Dispatch answers, its card keeps the level it drew rather than guess one.
test("dragging an own P2 child to No priority keeps its level until Dispatch answers", () => {
  const board = [
    ...priorityBoard,
    issue({ key: "ACME-4", parent: "ACME-1", priority: 2, rank: "d" }),
  ];
  const moved = moveIssueToLane(board, "ACME-4", "todo", null, 0);
  expect(moved?.input, "board drag to No priority PATCH").toEqual({ priority: null, rank: {} });
  expect(
    moved?.issues.find(({ key }) => key === "ACME-4"),
    "board's optimistic child, waiting on what it inherits"
  ).toMatchObject({ priority: null, priority_from: null, resolved_priority: 2 });
  expect(todoCellKeys(moved?.issues ?? [], 2), "board P2 lane").toEqual(["ACME-3", "ACME-4"]);
});

test("dragging an own P2 onto an inherited P0 card writes its own P0", () => {
  const target = laneDropTarget(priorityBoard, "ACME-3", "ACME-2");
  expect(target, "board drop target takes the receiving card's resolved lane").toEqual({
    status: "todo",
    lane: 0,
    insertionIndex: 1,
  });
  if (target === undefined) throw new Error("board drop target missing");
  const moved = moveIssueToLane(
    priorityBoard,
    "ACME-3",
    target.status,
    target.lane,
    target.insertionIndex
  );
  expect(moved?.input, "board drag to P0 PATCH").toEqual({
    priority: 0,
    rank: { after: "ACME-1", before: "ACME-2" },
  });
  expect(
    moved?.issues.find(({ key }) => key === "ACME-3"),
    "board's optimistic own P0"
  ).toMatchObject({
    priority: 0,
    resolved_priority: 0,
    priority_from: null,
  });
});
