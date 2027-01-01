import { expect, test } from "bun:test";

import type { Artifact } from "../../../api/types";
import { planOrder } from "../../plan/plan-order";
import { artifact, issueDetails } from "../decisions-filter/decisions-fixtures";
import type { NodeChip, TreeNode } from "../issue-tree";
import { BLOCK_ATTRIBUTE_LABELS, type NodeType } from "../page-words";
import { blockNodeId } from "../statement-rules";
import { planTaskRows } from "./gantt-rows";
import { type GanttEntry, writtenOrder } from "./plan-order";

const KEY = "CORE-1";
const PLAN = "plan-md";
/** Task nodes go through the same adapter as the view. */
function taskOrder(tasks: readonly TreeNode[]): readonly GanttEntry[] {
  const plan = artifact("artifact-plan", PLAN);
  return planOrder(
    planTaskRows({
      blocks: [],
      issue: { ...issueDetails(), artifacts: [plan], plan_artifact_id: plan.id },
      tasks,
    })
  );
}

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

test("a foreign need does not order the task after a local task with the same block id", () => {
  const foreign = unboundNeed("dispatch://CORE-2/artifact/plan-md#b-build");
  const consumer: TreeNode = { ...task("consume"), chips: [foreign] };
  const entries = taskOrder([consumer, task("build")]);
  expect(drawn(entries)).toEqual(["consume", "build"]);
  expect(entries.map((entry) => (entry.kind === "row" ? entry.row.dependsOn : null))).toEqual([
    [],
    [],
  ]);
});

test("a task can need a foreign task with the same block id without cycling", () => {
  const foreign = unboundNeed("dispatch://CORE-2/artifact/plan-md#b-build");
  expect(drawn(taskOrder([{ ...task("build"), chips: [foreign] }]))).toEqual(["build"]);
});

test("a need into another document of the issue does not point to a local task", () => {
  const other = unboundNeed("dispatch://CORE-1/artifact/notes-md#b-build");
  const consumer: TreeNode = { ...task("consume"), chips: [other] };
  const entries = taskOrder([consumer, task("build")]);
  expect(drawn(entries)).toEqual(["consume", "build"]);
  expect(entries.map((entry) => (entry.kind === "row" ? entry.row.dependsOn : null))).toEqual([
    [],
    [],
  ]);
  expect(drawn(taskOrder([{ ...task("build"), chips: [other] }]))).toEqual(["build"]);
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
  expect(drawn(taskOrder([localTask, localTarget]))).toEqual(["consume", "build"]);
  const ordered = taskOrder([specTask, specTarget]);
  expect(drawn(ordered)).toEqual(["build", "consume"]);
  const last = ordered.at(-1);
  expect(last?.kind === "row" ? last.row.dependsOn : []).toEqual([specTarget.id]);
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
  expect(drawn(taskOrder([needing, task("r1"), task("t1")]))).toEqual(["t2", "r1", "t1"]);
});

test("a node that is no plan task needs nothing and holds nothing up", () => {
  const entries = taskOrder([task("r1", [], "requirement"), task("t2", ["t1"]), task("t1")]);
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

test("each task depends on the tasks it needs, each once", () => {
  const dependsOn = (entries: readonly GanttEntry[]) =>
    entries.map((entry) =>
      entry.kind === "row" ? entry.row.dependsOn.map((key) => blockOf(key)) : []
    );
  expect(
    dependsOn(
      taskOrder([task("t1"), task("t2", ["t1"]), task("t3", ["t1"]), task("t4", ["t2", "t3"])])
    )
  ).toEqual([[], ["t1"], ["t1"], ["t2", "t3"]]);
  const twice: TreeNode = {
    ...task("t2"),
    chips: [{ ...need("t1"), ref: `${taskRef("t1")}@v1` }, need("t1")],
  };
  expect(dependsOn(taskOrder([task("t1"), twice]))).toEqual([[], ["t1"]]);
});
