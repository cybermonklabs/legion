import { expect, test } from "bun:test";

import { type PlanEntry, type PlanOrderRow, planOrder } from "./plan-order";
import { orderedPlanTasks, type PlanTask, planTaskKey } from "./plan-tasks";
import { childPlanTasks, type PlanTreePage } from "./plan-tree";
import { estimateMinutes, estimateWords } from "./task-size";
import { keptByWords } from "./words";

function row(key: string, dependsOn: readonly string[] = []): PlanOrderRow {
  return { dependsOn, key };
}

function drawn(entries: readonly PlanEntry<PlanOrderRow>[]): string[] {
  return entries.map((entry) =>
    entry.kind === "row" ? entry.row.key : `cycle ${entry.rows.map((one) => one.key).join(" ")}`
  );
}

test("a task stands after every task in its needs, wherever the plan writes it", () => {
  const entries = planOrder([row("t3", ["t2"]), row("t4"), row("t1"), row("t2", ["t1"])]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3", "t4"]);
});

test("a chain written in the order its needs allow is drawn in that order", () => {
  const entries = planOrder([row("t1"), row("t2", ["t1"]), row("t3", ["t2"]), row("t4")]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3", "t4"]);
});

test("a task needed by two tasks stands before both, each of them in the plan's own order", () => {
  const entries = planOrder([row("t2", ["t1"]), row("t3", ["t1"]), row("t1")]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3"]);
});

test("a task stands just above the first task that needs it, so a chain reads down the page", () => {
  const needs: Record<string, readonly string[]> = { c: ["b"], d: ["c"], e: ["a"] };
  const order = drawn(planOrder(["a", "b", "c", "d", "e"].map((id) => row(id, needs[id]))));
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
  const entries = planOrder([row("t1", ["t2"]), row("t2", ["t1"])]);
  expect(drawn(entries)).toEqual(["cycle t1 t2"]);
  expect(entries.every((entry) => entry.kind === "cycle")).toBe(true);
});

test("a cycle of three holds all three, in the plan's own order", () => {
  const entries = planOrder([row("t1", ["t3"]), row("t2", ["t1"]), row("t3", ["t2"])]);
  expect(drawn(entries)).toEqual(["cycle t1 t2 t3"]);
});

test("a task that needs itself is a cycle of one, and no step", () => {
  expect(drawn(planOrder([row("t1", ["t1"]), row("t2")]))).toEqual(["cycle t1", "t2"]);
});

test("what a cycle holds up keeps its place after the cycle, and what it waits on stands before", () => {
  const entries = planOrder([
    row("t4", ["t2"]),
    row("t2", ["t1", "t3"]),
    row("t3", ["t2"]),
    row("t1"),
  ]);
  expect(drawn(entries)).toEqual(["t1", "cycle t2 t3", "t4"]);
});

test("a task whose needs names a task the plan does not hold waits on nothing", () => {
  const entries = planOrder([row("t2", ["t9"]), row("t3", ["t1", "t9"]), row("t1")]);
  expect(drawn(entries)).toEqual(["t2", "t1", "t3"]);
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

test("an estimate is a whole number of minutes from 1 to 10,000, as the blocks read's JSON number", () => {
  for (const value of [
    undefined,
    "",
    "1m",
    "45m",
    "45",
    0,
    -1,
    1.5,
    10_001,
    Number.MAX_SAFE_INTEGER,
    Number.NaN,
    Number.POSITIVE_INFINITY,
  ]) {
    expect(estimateMinutes(value), String(value)).toBeUndefined();
  }
  expect(estimateMinutes(1)).toBe(1);
  expect(estimateMinutes(10_000)).toBe(10_000);
  expect(estimateWords(10_000)).toBe("166h40m");
});

const ROOT = "CORE-1";

function reference(issue: string, block: string): string {
  return `dispatch://${issue}/artifact/plan-md#b-${block}`;
}

function task(id: string, needs: readonly string[] = [], child?: string): PlanTask {
  return {
    id,
    needs,
    reference: reference(child ?? ROOT, id),
    serves: [],
    ...(child === undefined ? {} : { child }),
  };
}

function keys(entries: readonly PlanEntry<PlanTask>[]): string[] {
  return entries.map((entry) =>
    entry.kind === "row"
      ? planTaskKey(entry.row)
      : `cycle ${entry.rows.map((one) => planTaskKey(one)).join(" ")}`
  );
}

test("a child's task is keyed by its issue, and a need across the two issues orders both ways", () => {
  const entries = orderedPlanTasks([
    task("t1", [reference("CORE-2", "c2")]),
    task("t2"),
    task("c1", [reference(ROOT, "t2")], "CORE-2"),
    task("c2", [`${reference("CORE-2", "c1").replace("#", "@v2#")}`], "CORE-2"),
  ]);
  expect(keys(entries)).toEqual(["t2", "CORE-2/c1", "CORE-2/c2", "t1"]);
});

test("a child's task with the parent's block id is its own step", () => {
  const entries = orderedPlanTasks([task("same"), task("same", [], "CORE-2")]);
  expect(keys(entries)).toEqual(["same", "CORE-2/same"]);
});

function node(
  issue: string,
  block: string,
  position: number,
  extra: Partial<PlanTreePage["nodes"][number]> = {}
): PlanTreePage["nodes"][number] {
  return {
    attributes: {},
    author: [],
    block_id: block,
    child_count: 0,
    document: { artifact_id: `a-${issue}`, position, slug: "plan-md" },
    id: `${issue}/plan-md#${block}`,
    issue,
    kind: "block",
    made_at: null,
    parent: null,
    rank: null,
    role: "query",
    state: "live",
    supertag: "plan_task",
    text: `Task ${block} of ${issue}`,
    visibility: "project",
    ...extra,
  };
}

test("the tree read gives the children's tasks in their plans' order, with needs, serves and size", () => {
  const issueNode = {
    ...node("CORE-3", "", 0),
    block_id: undefined,
    id: "CORE-3",
    kind: "issue",
    supertag: "issue",
  };
  const page: PlanTreePage = {
    cursor: null,
    nodes: [
      node(ROOT, "t1", 0),
      issueNode,
      node("CORE-3", "d1", 0),
      node("CORE-2", "c2", 1, { attributes: { size: "90" } }),
      node("CORE-2", "c1", 0, { supertag: "plan_role" }),
      node("CORE-2", "c0", 0),
    ],
    tuples: [
      {
        from: { id: "CORE-2/plan-md#c2", kind: "block" },
        kind: "needs",
        to: { id: "CORE-2/plan-md#c0", kind: "block" },
      },
      {
        from: { id: "CORE-2/plan-md#c2", kind: "block" },
        kind: "serves",
        to: { id: "CORE-2/spec-md#r-one", kind: "block" },
      },
    ],
  };
  const tasks = childPlanTasks(ROOT, [page], ["CORE-2", "CORE-3"]);
  expect(tasks.map((one) => planTaskKey(one))).toEqual(["CORE-2/c0", "CORE-2/c2", "CORE-3/d1"]);
  expect(tasks[1]).toEqual({
    child: "CORE-2",
    id: "c2",
    needs: ["dispatch://CORE-2/artifact/plan-md#b-c0"],
    reference: "dispatch://CORE-2/artifact/plan-md#b-c2",
    serves: ["dispatch://CORE-2/artifact/spec-md#b-r-one"],
    size: 90,
    words: "Task c2 of CORE-2",
  });
  expect(tasks[0]?.size).toBeUndefined();
});

test("the words of ?q= keep the rows that hold them, in any case, and no words keep every row", () => {
  const rows = [
    { key: "a", words: "Write the Parser" },
    { key: "b", words: "Test it" },
  ];
  const kept = (query: string | null) =>
    keptByWords(
      rows,
      query,
      (one) => one.words,
      (one) => one.key
    );
  expect(kept("  parser ")).toEqual(new Set(["a"]));
  expect(kept("nothing")).toEqual(new Set());
  expect(kept("")).toBeUndefined();
  expect(kept(null)).toBeUndefined();
});
