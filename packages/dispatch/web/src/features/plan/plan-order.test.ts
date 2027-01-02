import { expect, test } from "bun:test";
import type { PlanEntry } from "../issue-page/plan-filter/plan-order";
import type { ItemReference } from "../refs/routes";
import { orderedPlanTasks, type PlanTask, planTaskKey } from "./plan-tasks";
import { childPlanTasks, type PlanTreePage } from "./plan-tree";
import { keptByWords } from "./words";

const ROOT = "CORE-1";

function reference(issue: string, block: string): ItemReference {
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

test("a task stands after every task its needs name, and tasks that need each other are one cycle", () => {
  const entries = orderedPlanTasks([
    task("t3", [reference(ROOT, "t2")]),
    task("t4", [reference(ROOT, "t5")]),
    task("t1"),
    task("t2", [reference(ROOT, "t1")]),
    task("t5", [reference(ROOT, "t4")]),
  ]);
  expect(keys(entries)).toEqual(["t1", "t2", "t3", "cycle t4 t5"]);
});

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
