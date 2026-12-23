import { expect, test } from "bun:test";

import type { Artifact } from "../../../api/types";
import type { NodeChip, TreeNode } from "../issue-tree";
import { BLOCK_ATTRIBUTE_LABELS, type NodeType } from "../page-words";
import { blockNodeId } from "../statement-rules";
import { needsChip, type PlanEntry, planChart, planOrder, writtenOrder } from "./plan-order";

const KEY = "CORE-1";
const PLAN = "plan-md";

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

function need(blockId: string): NodeChip {
  return { ...unboundNeed(taskRef(blockId), blockId), localNeedId: blockNodeId(PLAN, blockId) };
}

function unboundNeed(reference: string, name = "build"): NodeChip {
  return { ...chip(reference, name), label: BLOCK_ATTRIBUTE_LABELS.needs };
}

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

function drawn(entries: readonly PlanEntry[]): string[] {
  return entries.map((entry) =>
    entry.kind === "step"
      ? blockOf(entry.task.id)
      : `cycle ${entry.tasks.map((one) => blockOf(one.id)).join(" ")}`
  );
}

function blockOf(id: string): string {
  return id.slice(id.lastIndexOf("#b-") + 3);
}

test("a task stands after every task in its needs, wherever the plan writes it", () => {
  const entries = planOrder([task("t3", ["t2"]), task("t4"), task("t1"), task("t2", ["t1"])]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3", "t4"]);
});

test("a chain written in the order its needs allow is drawn in that order", () => {
  const entries = planOrder([task("t1"), task("t2", ["t1"]), task("t3", ["t2"]), task("t4")]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3", "t4"]);
});

test("a task needed by two tasks stands before both, each of them in the plan's own order", () => {
  const entries = planOrder([task("t2", ["t1"]), task("t3", ["t1"]), task("t1")]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3"]);
});

test("a task stands just above the first task that needs it, so a chain reads down the page", () => {
  const needs: Record<string, readonly string[]> = {
    c: ["b"],
    d: ["c"],
    e: ["a"],
  };
  const order = drawn(planOrder(["a", "b", "c", "d", "e"].map((id) => task(id, needs[id]))));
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
  const entries = planOrder([task("t1", ["t2"]), task("t2", ["t1"])]);
  expect(drawn(entries)).toEqual(["cycle t1 t2"]);
  expect(entries.every((entry) => entry.kind === "cycle")).toBe(true);
});

test("a cycle of three holds all three, in the plan's own order", () => {
  const entries = planOrder([task("t1", ["t3"]), task("t2", ["t1"]), task("t3", ["t2"])]);
  expect(drawn(entries)).toEqual(["cycle t1 t2 t3"]);
});

test("a task that needs itself is a cycle of one, and no step", () => {
  const entries = planOrder([task("t1", ["t1"]), task("t2")]);
  expect(drawn(entries)).toEqual(["cycle t1", "t2"]);
});

test("what a cycle holds up keeps its place after the cycle, and what it waits on stands before", () => {
  const entries = planOrder([
    task("t4", ["t2"]),
    task("t2", ["t1", "t3"]),
    task("t3", ["t2"]),
    task("t1"),
  ]);
  expect(drawn(entries)).toEqual(["t1", "cycle t2 t3", "t4"]);
});

test("a task whose needs names a task the plan does not hold waits on nothing", () => {
  const entries = planOrder([task("t2", ["t9"]), task("t3", ["t1", "t9"]), task("t1")]);
  expect(drawn(entries)).toEqual(["t2", "t1", "t3"]);
});

test("a foreign need does not order the task after a local task with the same block id", () => {
  const foreign = unboundNeed("dispatch://CORE-2/artifact/plan-md#b-build");
  const consumer: TreeNode = { ...task("consume"), chips: [foreign] };
  const entries = planOrder([consumer, task("build")]);
  expect(drawn(entries)).toEqual(["consume", "build"]);
  expect(planChart(entries).rows).toEqual([
    { kind: "bar", task: consumer, needs: [], start: 0 },
    { kind: "bar", task: task("build"), needs: [], start: 0 },
  ]);
});

test("a task can need a foreign task with the same block id without cycling", () => {
  const foreign = unboundNeed("dispatch://CORE-2/artifact/plan-md#b-build");
  expect(drawn(planOrder([{ ...task("build"), chips: [foreign] }]))).toEqual(["build"]);
});

test("a need into another document of the issue does not point to a local task", () => {
  const other = unboundNeed("dispatch://CORE-1/artifact/notes-md#b-build");
  const consumer: TreeNode = { ...task("consume"), chips: [other] };
  const entries = planOrder([consumer, task("build")]);
  expect(drawn(entries)).toEqual(["consume", "build"]);
  expect(planChart(entries).rows).toEqual([
    { kind: "bar", task: consumer, needs: [], start: 0 },
    { kind: "bar", task: task("build"), needs: [], start: 0 },
  ]);
  expect(drawn(planOrder([{ ...task("build"), chips: [other] }]))).toEqual(["build"]);
});

test("a spec pointer names its primary document, not a plan task in another document", () => {
  const specSlug = "primary-md";
  const primaryTask = (id: string): TreeNode => ({
    ...task(id),
    id: blockNodeId(specSlug, id),
    reference: `dispatch://CORE-1/spec#b-${id}`,
  });
  const specNeed = unboundNeed("dispatch://CORE-1/spec#b-build");
  const localTarget = task("build");
  const specTarget = primaryTask("build");
  const localTask = { ...task("consume"), chips: [specNeed] };
  const resolved = { ...specNeed, localNeedId: specTarget.id };
  const specTask = { ...primaryTask("consume"), chips: [resolved] };
  expect(drawn(planOrder([localTask, localTarget]))).toEqual(["consume", "build"]);
  const ordered = planOrder([specTask, specTarget]);
  expect(drawn(ordered)).toEqual(["build", "consume"]);
  expect(planChart(ordered).rows.at(-1)).toEqual({
    kind: "bar",
    needs: [specTarget],
    start: 1,
    task: specTask,
  });
  expect(needsChip(specTask, specTarget)).toBe(resolved);
});

test("a need chip names only a task in its own issue and document", () => {
  const needed = task("build");
  const local = need("build");
  const other = unboundNeed("dispatch://CORE-1/artifact/notes-md#b-build");
  const foreign = unboundNeed("dispatch://CORE-2/artifact/plan-md#b-build");
  const consumer: TreeNode = { ...task("consume"), chips: [foreign, other] };
  expect(needsChip(consumer, needed)).toBeUndefined();
  expect(needsChip({ ...consumer, chips: [foreign, other, local] }, needed)).toBe(local);
});

test("a chip that is no needs pointer is no need, whatever it names", () => {
  const cited = task("t2");
  const needing: TreeNode = {
    ...cited,
    chips: [
      chip(`dispatch://${KEY}/artifact/${PLAN}`, "The plan"),
      chip(`dispatch://${KEY}/spec#b-r1`, "A statement"),
      chip(taskRef("t1"), "Task t1"),
    ],
  };
  expect(drawn(planOrder([needing, task("r1"), task("t1")]))).toEqual(["t2", "r1", "t1"]);
});

test("a node that is no plan task needs nothing and holds nothing up", () => {
  const entries = planOrder([task("r1", [], "requirement"), task("t2", ["t1"]), task("t1")]);
  expect(drawn(entries)).toEqual(["r1", "t1", "t2"]);
});

test("tasks given grouped by statement come back in the order the plan writes them", () => {
  const artifacts = new Map<string, Artifact>([
    [PLAN, { id: "artifact-plan", slug: PLAN } as Artifact],
    ["notes-md", { id: "artifact-notes", slug: "notes-md" } as Artifact],
  ]);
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

test("a bar starts where every task it needs has ended", () => {
  const chart = planChart(
    planOrder([task("t1"), task("t2", ["t1"]), task("t3", ["t1"]), task("t4", ["t2", "t3"])])
  );
  expect(
    chart.rows.map((row) => (row.kind === "bar" ? [blockOf(row.task.id), row.start] : ["cycle"]))
  ).toEqual([
    ["t1", 0],
    ["t2", 1],
    ["t3", 1],
    ["t4", 2],
  ]);
  expect(chart.end).toBe(3);
  expect(
    chart.rows.map((row) => (row.kind === "bar" ? row.needs.map((one) => blockOf(one.id)) : []))
  ).toEqual([[], ["t1"], ["t1"], ["t2", "t3"]]);
  const twice: TreeNode = {
    ...task("t2"),
    chips: [{ ...need("t1"), ref: `${taskRef("t1")}@v1` }, need("t1")],
  };
  const pinned = planChart(planOrder([task("t1"), twice]));
  expect(
    pinned.rows.map((row) => (row.kind === "bar" ? row.needs.map((one) => blockOf(one.id)) : []))
  ).toEqual([[], ["t1"]]);
});

test("a cycle is one row of the chart at its place, and what waits on it starts after it", () => {
  const chart = planChart(
    planOrder([task("t4", ["t3"]), task("t2", ["t3", "t1"]), task("t3", ["t2"]), task("t1")])
  );
  expect(
    chart.rows.map((row) =>
      row.kind === "bar"
        ? `${blockOf(row.task.id)}@${row.start}`
        : `cycle ${row.tasks.map((one) => blockOf(one.id)).join(" ")}`
    )
  ).toEqual(["t1@0", "cycle t2 t3", "t4@2"]);
  const last = chart.rows.at(-1);
  expect(last?.kind === "bar" ? last.needs.map((one) => blockOf(one.id)) : []).toEqual(["t3"]);
});

test("a plan with no tasks is a chart with no rows", () => {
  expect(planChart([])).toEqual({ end: 1, rows: [] });
});
