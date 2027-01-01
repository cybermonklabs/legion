import { expect, test } from "bun:test";

import type { ArtifactBlock } from "../../../api/types";
import { artifact } from "../../issue-page/decisions-filter/decisions-fixtures";
import { planTasks } from "../plan-tasks";
import { planTaskRows } from "./gantt-rows";
import { type GanttEntry, planChart, planOrder } from "./plan-order";

const KEY = "CORE-1";
const PLAN = "plan-md";
const NOW = Date.parse("2026-11-24T19:00:00Z");
const HOUR = 3_600_000;
const OPTIONS = { now: NOW, ticks: 12, timeZone: "America/Los_Angeles" };

/** Plan blocks go through the same reads as the view. Chart cases give each block 60 minutes. */
function taskOrder(given: readonly ArtifactBlock[], estimated = false): readonly GanttEntry[] {
  const blocks = estimated
    ? given.map((block) => ({
        ...block,
        attributes: [
          ...(block.attributes ?? []),
          { kind: "minutes" as const, name: "size", value: 60 },
        ],
      }))
    : given;
  const tasks = planTasks(artifact("artifact-plan", PLAN), blocks);
  return planOrder(
    planTaskRows({
      blocks,
      issue: { closed_at: null },
      names: new Map(tasks.map((one) => [one.reference, `Task ${one.id}`])),
      steps: undefined,
      tasks,
    })
  );
}

function taskRef(blockId: string): string {
  return `dispatch://${KEY}/artifact/${PLAN}#b-${blockId}`;
}

function block(
  id: string,
  attributes: Readonly<Record<string, string>> = {},
  type = "plan_task"
): ArtifactBlock {
  return {
    attributes: Object.entries(attributes).map(([name, value]) => ({
      kind: "block[]",
      name,
      value,
    })),
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type,
  };
}

function task(id: string, needs: readonly string[] = []): ArtifactBlock {
  return needing(id, needs.map(taskRef));
}

function needing(id: string, references: readonly string[]): ArtifactBlock {
  return block(id, references.length === 0 ? {} : { needs: references.join(" ") });
}

function drawn(entries: readonly GanttEntry[]): string[] {
  return entries.map((entry) =>
    entry.kind === "row" ? entry.row.key : `cycle ${entry.rows.map((one) => one.key).join(" ")}`
  );
}

function startsOf(entries: readonly GanttEntry[]) {
  return planChart(entries, OPTIONS).rows.map((row) =>
    row.kind === "row" ? row.planned?.from : null
  );
}

test("a task stands after every task in its needs, wherever the plan writes it", () => {
  const entries = taskOrder([task("t3", ["t2"]), task("t4"), task("t1"), task("t2", ["t1"])]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3", "t4"]);
  expect(drawn(taskOrder([task("t3"), task("t4"), task("t1"), task("t2")]))).toEqual([
    "t3",
    "t4",
    "t1",
    "t2",
  ]);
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
  const entries = taskOrder([
    task("t4", ["t2"]),
    task("t2", ["t1", "t3"]),
    task("t3", ["t2"]),
    task("t1"),
  ]);
  expect(drawn(entries)).toEqual(["t1", "cycle t2 t3", "t4"]);
});

test("a task whose needs names a task the plan does not hold waits on nothing", () => {
  const entries = taskOrder([task("t2", ["t9"]), task("t3", ["t1", "t9"]), task("t1")]);
  expect(drawn(entries)).toEqual(["t2", "t1", "t3"]);
});

test("a foreign need does not order the task after a local task with the same block id", () => {
  const foreign = "dispatch://CORE-2/artifact/plan-md#b-build";
  const entries = taskOrder([needing("consume", [foreign]), task("build")], true);
  expect(drawn(entries)).toEqual(["consume", "build"]);
  expect(startsOf(entries)).toEqual([NOW, NOW]);
  expect(planChart(entries, OPTIONS).arrows).toEqual([]);
  const local = taskOrder([needing("consume", [taskRef("build")]), task("build")], true);
  expect(drawn(local)).toEqual(["build", "consume"]);
  expect(startsOf(local)).toEqual([NOW, NOW + HOUR]);
});

test("a task can need a foreign task with the same block id without cycling", () => {
  const foreign = "dispatch://CORE-2/artifact/plan-md#b-build";
  expect(drawn(taskOrder([needing("build", [foreign])]))).toEqual(["build"]);
  expect(drawn(taskOrder([needing("build", [taskRef("build")])]))).toEqual(["cycle build"]);
});

test("a need into another document of the issue does not point to a local task", () => {
  const other = "dispatch://CORE-1/artifact/notes-md#b-build";
  const entries = taskOrder([needing("consume", [other]), task("build")], true);
  expect(drawn(entries)).toEqual(["consume", "build"]);
  expect(startsOf(entries)).toEqual([NOW, NOW]);
  expect(planChart(entries, OPTIONS).arrows).toEqual([]);
  expect(drawn(taskOrder([needing("build", [other])]))).toEqual(["build"]);
});

test("a spec pointer does not name the plan task with the same block id", () => {
  const spec = "dispatch://CORE-1/spec#b-build";
  expect(drawn(taskOrder([needing("consume", [spec]), task("build")]))).toEqual([
    "consume",
    "build",
  ]);
});

test("a pointer that is no need is no need, whatever it names", () => {
  const cites = block("t2", { serves: `dispatch://${KEY}/spec#b-r1 ${taskRef("t1")}` });
  expect(drawn(taskOrder([cites, task("t1")]))).toEqual(["t2", "t1"]);
  expect(drawn(taskOrder([task("t2", ["t1"]), task("t1")]))).toEqual(["t1", "t2"]);
});

test("a block that is no plan task is no row and holds nothing up", () => {
  const requirement = block("r1", {}, "requirement");
  const entries = taskOrder([requirement, task("t2", ["t1", "r1"]), task("t1")]);
  expect(drawn(entries)).toEqual(["t1", "t2"]);
});

test("a plan with no tasks draws nothing", () => {
  expect(planOrder([])).toEqual([]);
});

test("dependencies place each row after what it needs and group a cycle, and duplicate keys keep their first row", () => {
  const rows = [
    { dependsOn: ["b"], key: "c", label: "C" },
    { dependsOn: [], key: "free", label: "Free" },
    { dependsOn: [], key: "a", label: "A" },
    { dependsOn: ["a"], key: "b", label: "B" },
    { dependsOn: ["missing"], key: "a", label: "Duplicate" },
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
      { dependsOn: ["b"], key: "a", label: "A" },
      { dependsOn: ["a"], key: "b", label: "B" },
    ])
  ).toEqual([
    {
      kind: "cycle",
      rows: [
        { dependsOn: ["b"], key: "a", label: "A" },
        { dependsOn: ["a"], key: "b", label: "B" },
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
  expect(chart.rows.map((row) => (row.kind === "row" ? [row.row.key, row.planned?.from] : ["cycle"]))).toEqual([
    ["t1", NOW],
    ["t2", NOW + HOUR],
    ["t3", NOW + HOUR],
    ["t4", NOW + 2 * HOUR],
  ]);
  expect(chart.axis.to).toBe(NOW + 3 * HOUR);
  expect(chart.rows.map((row) => (row.kind === "row" ? row.row.dependsOn : []))).toEqual([
    [],
    ["t1"],
    ["t1"],
    ["t2", "t3"],
  ]);
  const pin = `${taskRef("t1")}@v1`;
  const twice = needing("t2", [pin, taskRef("t1")]);
  const pinned = planChart(taskOrder([task("t1"), twice], true), OPTIONS);
  expect(pinned.rows.map((row) => (row.kind === "row" ? row.row.dependsOn : []))).toEqual([
    [],
    ["t1"],
  ]);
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
        ? `${row.row.key}@${row.planned?.from}`
        : `cycle ${row.rows.map((one) => one.key).join(" ")}`
    )
  ).toEqual([`t1@${NOW}`, "cycle t2 t3", `t4@${NOW + HOUR}`]);
  // Each cycle member plans from its own outside dependencies: t3 has none, so ends after 1h.
  const last = chart.rows.at(-1);
  expect(last?.kind === "row" ? last.row.dependsOn : []).toEqual(["t3"]);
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
