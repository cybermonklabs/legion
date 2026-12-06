import { expect, test } from "bun:test";

import type { Artifact, ArtifactBlock } from "../../../api/types";
import { artifact, issueDetails } from "../decisions-filter/decisions-fixtures";
import type { NodeChip, TreeNode } from "../issue-tree";
import { BLOCK_ATTRIBUTE_LABELS, type NodeType } from "../page-words";
import { blockNodeId } from "../statement-rules";
import { planTaskRows } from "./gantt-rows";
import { type GanttEntry, planChart, planOrder, writtenOrder } from "./plan-order";

/**
 * The plan's order, read off the edges today's model holds.
 *
 * The nodes are built as `issue-tree.ts` builds them from the plan document's blocks: a task's
 * id is `<slug>#b-<block id>` (`statement-rules.ts`'s `blockNodeId`), and its `needs` are its chips,
 * each naming its target by that target's own `dispatch://` address (`placeBlocks`).
 */

const KEY = "CORE-1";
const PLAN = "plan-md";
const NOW = Date.parse("2026-11-24T19:00:00Z");
const HOUR = 3_600_000;
const OPTIONS = { now: NOW, ticks: 12, timeZone: "America/Los_Angeles" };

/** Task nodes go through the same adapter as the view. Chart cases give each block 1h. */
function taskOrder(tasks: readonly TreeNode[], estimated = false): readonly GanttEntry[] {
  const plan = artifact("artifact-plan", PLAN);
  const blocks: ArtifactBlock[] = estimated
    ? tasks.map((task) => ({
        attributes: [{ kind: "string", name: "size", value: "1h" }],
        from: 0,
        id: blockOf(task.id),
        references: { asks: 0, comments: 0 },
        to: 1,
        token: task.id,
        type: task.type,
      }))
    : [];
  return planOrder(
    planTaskRows({
      blocks,
      issue: { ...issueDetails(), artifacts: [plan], plan_artifact_id: plan.id },
      steps: undefined,
      tasks,
    })
  );
}

/** The address of one block of the plan, as a `needs` pointer holds it. */
function taskRef(blockId: string): string {
  return `dispatch://${KEY}/artifact/${PLAN}#b-${blockId}`;
}

function chip(ref: string, name = ""): NodeChip {
  return {
    answered: name !== "",
    gone: false,
    ...(name === "" ? {} : { reading: { words: name } }),
    ref,
  };
}

/** The chip the tree draws for one `needs` pointer of a task's block (`tree-drafts.ts`'s
 *  `placeBlocks`): the target's name under the attribute's own word. */
function need(blockId: string): NodeChip {
  return { ...chip(taskRef(blockId), blockId), label: BLOCK_ATTRIBUTE_LABELS.needs };
}

/** One plan task, by its block id, with the block ids of the tasks it needs. */
function task(
  blockId: string,
  needs: readonly string[] = [],
  type: NodeType = "plan_task"
): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: needs.map(need),
    facts: [],
    gaps: [],
    held: 0,
    id: blockNodeId(PLAN, blockId),
    question: false,
    reference: taskRef(blockId),
    replaced: false,
    text: `Task ${blockId}`,
    transcluded: false,
    type,
    waiting: false,
  };
}

/** What the order draws, in order: a step by its block id, a cycle by the block ids in it. */
function drawn(entries: readonly GanttEntry[]): string[] {
  return entries.map((entry) =>
    entry.kind === "row"
      ? blockOf(entry.row.key)
      : `cycle ${entry.rows.map((one) => blockOf(one.key)).join(" ")}`
  );
}

function blockOf(id: string): string {
  return id.slice(id.lastIndexOf("#b-") + 3);
}

test("a task stands after every task in its needs, wherever the plan writes it", () => {
  // Written as the chain's last task, a free task, then the chain's first two: the walk starts
  // from the chain's last task, which nothing needs, and places the chain above it first to last;
  // then from the free task, which nothing needs either.
  const entries = taskOrder([task("t3", ["t2"]), task("t4"), task("t1"), task("t2", ["t1"])]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3", "t4"]);
});

test("a chain written in the order its needs allow is drawn in that order", () => {
  const entries = taskOrder([task("t1"), task("t2", ["t1"]), task("t3", ["t2"]), task("t4")]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3", "t4"]);
});

test("a task needed by two tasks stands before both, each of them in the plan's own order", () => {
  const entries = taskOrder([task("t2", ["t1"]), task("t3", ["t1"]), task("t1")]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3"]);
});

test("a task stands just above the first task that needs it, so a chain reads down the page", () => {
  // Written a to e. The walk starts from d, the first task nothing needs, and places what it
  // needs above it: c, and above c, b. Then it starts from e, the next task nothing needs, and
  // places a above it. So a, which needs nothing, stands just above e and not at the top.
  const needs: Record<string, readonly string[]> = {
    c: ["b"],
    d: ["c"],
    e: ["a"],
  };
  const order = drawn(taskOrder(["a", "b", "c", "d", "e"].map((id) => task(id, needs[id]))));
  expect(order).toEqual(["b", "c", "d", "a", "e"]);
  for (const [later, needed] of Object.entries(needs)) {
    for (const earlier of needed) {
      expect(order.indexOf(earlier), `${later} stands after ${earlier}`).toBeLessThan(
        order.indexOf(later)
      );
    }
  }
  // Each task something needs is the row right before the first task that needs it.
  for (const earlier of new Set(Object.values(needs).flat())) {
    const firstNeeding = Math.min(
      ...Object.entries(needs)
        .filter(([, needed]) => needed.includes(earlier))
        .map(([later]) => order.indexOf(later))
    );
    expect(order.indexOf(earlier) + 1, `${earlier} stands right before what first needs it`).toBe(
      firstNeeding
    );
  }
});

test("tasks that need each other are one cycle, and nothing of theirs is a step", () => {
  const entries = taskOrder([task("t1", ["t2"]), task("t2", ["t1"])]);
  expect(drawn(entries)).toEqual(["cycle t1 t2"]);
  expect(entries.every((entry) => entry.kind === "cycle")).toBe(true);
});

test("a cycle of three holds all three, in the plan's own order", () => {
  const entries = taskOrder([task("t1", ["t3"]), task("t2", ["t1"]), task("t3", ["t2"])]);
  expect(drawn(entries)).toEqual(["cycle t1 t2 t3"]);
});

test("a task that needs itself is a cycle of one, and no step", () => {
  const entries = taskOrder([task("t1", ["t1"]), task("t2")]);
  expect(drawn(entries)).toEqual(["cycle t1", "t2"]);
});

test("what a cycle holds up keeps its place after the cycle, and what it waits on stands before", () => {
  // The first task is needed by the cycle, and the fourth waits on it: the cycle is one place in
  // the order like any other, so the first task stands before it and the fourth after.
  const entries = taskOrder([
    task("t4", ["t2"]),
    task("t2", ["t1", "t3"]),
    task("t3", ["t2"]),
    task("t1"),
  ]);
  expect(drawn(entries)).toEqual(["t1", "cycle t2 t3", "t4"]);
});

test("a task whose needs names a task the plan does not hold waits on nothing", () => {
  // The pointer reads, and nothing in this plan answers to it: the task keeps the place the
  // plan gave it, and the task it does need still stands before it.
  const entries = taskOrder([task("t2", ["t9"]), task("t3", ["t1", "t9"]), task("t1")]);
  expect(drawn(entries)).toEqual(["t2", "t1", "t3"]);
});

test("a chip that is no needs pointer is no need, whatever it names", () => {
  // The chip a task's own words earn, which names a document and no block of it
  // (`tree-drafts.ts`'s `addDocumentChips`); a chip naming a block of another document whose
  // block id a task of this plan also has; and a chip naming a task of this plan that the
  // task's words cite and its `needs` do not. None of them says "needs", so none is one.
  const cited = task("t2");
  const needing: TreeNode = {
    ...cited,
    chips: [
      chip(`dispatch://${KEY}/artifact/${PLAN}`, "The plan"),
      chip(`dispatch://${KEY}/spec#b-r1`, "A statement"),
      chip(taskRef("t1"), "Task t1"),
    ],
  };
  expect(drawn(taskOrder([needing, task("r1"), task("t1")]))).toEqual(["t2", "r1", "t1"]);
});

test("a node that is no plan task needs nothing and holds nothing up", () => {
  const entries = taskOrder([task("r1", [], "requirement"), task("t2", ["t1"]), task("t1")]);
  expect(drawn(entries)).toEqual(["r1", "t1", "t2"]);
});

// The filter's view hands the tasks over grouped by the statement each one serves, which is the
// spec's order, and the plan's own order is the one its document writes.
test("tasks given grouped by statement come back in the order the plan writes them", () => {
  const artifacts = new Map<string, Artifact>([
    [PLAN, { id: "artifact-plan", slug: PLAN } as Artifact],
    ["notes-md", { id: "artifact-notes", slug: "notes-md" } as Artifact],
  ]);
  // A task of a document whose blocks read has not answered, which `written` leaves out: the
  // page holds no place for it.
  const unread: TreeNode = { ...task("n1"), id: blockNodeId("notes-md", "n1") };
  const given = [task("t3", ["t1"]), unread, task("t1"), task("t2"), task("t1")];
  const written: ReadonlyMap<string, readonly string[]> = new Map([
    ["artifact-plan", ["t1", "t2", "t3"]],
  ]);
  expect(writtenOrder(given, artifacts, written).map((one) => blockOf(one.id))).toEqual([
    "t1",
    "t1",
    "t2",
    "t3",
    "n1",
  ]);
  // Both documents read: they stand in the order `written` holds them, the notes first.
  const both: ReadonlyMap<string, readonly string[]> = new Map([
    ["artifact-notes", ["n1"]],
    ["artifact-plan", ["t1", "t2", "t3"]],
  ]);
  expect(writtenOrder(given, artifacts, both).map((one) => blockOf(one.id))).toEqual([
    "n1",
    "t1",
    "t1",
    "t2",
    "t3",
  ]);
  // With no document read, every task keeps the place it was given.
  expect(writtenOrder(given, artifacts, new Map()).map((one) => blockOf(one.id))).toEqual([
    "t3",
    "n1",
    "t1",
    "t2",
    "t1",
  ]);
});

test("a plan with no tasks draws nothing", () => {
  expect(planOrder([])).toEqual([]);
});

test("both dependency kinds place each row after what it needs and group a cycle, and duplicate keys keep their first row", () => {
  const rows = [
    { dependsOn: [{ key: "b", kind: "merge_after" as const }], key: "c", label: "C" },
    { dependsOn: [], key: "free", label: "Free" },
    { dependsOn: [], key: "a", label: "A" },
    { dependsOn: [{ key: "a", kind: "blocked_by" as const }], key: "b", label: "B" },
    { dependsOn: [{ key: "missing", kind: "merge_after" as const }], key: "a", label: "Duplicate" },
  ];
  const entries = planOrder(rows);
  expect(entries.map((entry) => (entry.kind === "row" ? entry.row.label : "cycle"))).toEqual([
    "A",
    "B",
    "C",
    "Free",
  ]);
  expect(
    planOrder([
      { dependsOn: [{ key: "b", kind: "merge_after" }], key: "a", label: "A" },
      { dependsOn: [{ key: "a", kind: "blocked_by" }], key: "b", label: "B" },
    ])
  ).toEqual([
    {
      kind: "cycle",
      rows: [
        { dependsOn: [{ key: "b", kind: "merge_after" }], key: "a", label: "A" },
        { dependsOn: [{ key: "a", kind: "blocked_by" }], key: "b", label: "B" },
      ],
    },
  ]);
});

// Each task holds its 1h block estimate on the wall clock, from now or from its needs' ends.
test("a bar starts where every task it needs has ended", () => {
  const chart = planChart(
    taskOrder([task("t1"), task("t2", ["t1"]), task("t3", ["t1"]), task("t4", ["t2", "t3"])], true),
    OPTIONS
  );
  expect(
    chart.rows.map((row) =>
      row.kind === "row" ? [blockOf(row.row.key), row.planned?.from] : ["cycle"]
    )
  ).toEqual([
    ["t1", NOW],
    ["t2", NOW + HOUR],
    ["t3", NOW + HOUR],
    ["t4", NOW + 2 * HOUR],
  ]);
  expect(chart.axis.to).toBe(NOW + 3 * HOUR);
  expect(
    chart.rows.map((row) =>
      row.kind === "row" ? row.row.dependsOn.map((one) => blockOf(one.key)) : []
    )
  ).toEqual([[], ["t1"], ["t1"], ["t2", "t3"]]);
  const twice: TreeNode = {
    ...task("t2"),
    chips: [{ ...need("t1"), ref: `${taskRef("t1")}@v1` }, need("t1")],
  };
  const pinned = planChart(taskOrder([task("t1"), twice], true), OPTIONS);
  expect(
    pinned.rows.map((row) =>
      row.kind === "row" ? row.row.dependsOn.map((one) => blockOf(one.key)) : []
    )
  ).toEqual([[], ["t1"]]);
  expect(pinned.arrows).toHaveLength(1);
  for (const row of chart.rows) {
    if (row.kind === "row") expect((row.planned?.to ?? 0) - (row.planned?.from ?? 0)).toBe(HOUR);
  }
});

test("a cycle is one row of the chart at its place, and what waits on it starts after it", () => {
  const chart = planChart(
    taskOrder([task("t4", ["t3"]), task("t2", ["t3", "t1"]), task("t3", ["t2"]), task("t1")], true),
    OPTIONS
  );
  expect(
    chart.rows.map((row) =>
      row.kind === "row"
        ? `${blockOf(row.row.key)}@${row.planned?.from}`
        : `cycle ${row.rows.map((one) => blockOf(one.key)).join(" ")}`
    )
  ).toEqual([`t1@${NOW}`, "cycle t2 t3", `t4@${NOW + HOUR}`]);
  // Each cycle member plans from its own outside dependencies: t3 has none, so ends after 1h.
  const last = chart.rows.at(-1);
  expect(last?.kind === "row" ? last.row.dependsOn.map((one) => blockOf(one.key)) : []).toEqual([
    "t3",
  ]);
});

test("a plan with no tasks is a chart with no rows", () => {
  const chart = planChart([], OPTIONS);
  expect(chart).toEqual({
    arrows: [],
    axis: {
      from: NOW,
      step: HOUR,
      ticks: [
        { at: NOW, day: false },
        { at: NOW + HOUR, day: false },
      ],
      to: NOW + HOUR,
    },
    now: NOW,
    rows: [],
  });
});
