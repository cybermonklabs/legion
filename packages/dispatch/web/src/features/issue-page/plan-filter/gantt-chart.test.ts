import { expect, setSystemTime, test } from "bun:test";
import type { ArtifactBlock, BlockAttributeValue, IssueDetails } from "@legion/contracts";

import { estimateMinutes, estimateWords } from "../../../lib/estimate";
import { artifact, issueDetails, node } from "../issue-read-fixtures";
import type { NodeChip, TreeNode } from "../issue-tree";
import { BLOCK_ATTRIBUTE_LABELS } from "../page-words";
import { blockNodeId } from "../statement-rules";
import { childIssue, TIMELINE_NOW, timelineRun, timelineTask } from "../timeline/timeline-fixture";
import { SHAPE_MIN_WIDTH, spanStyle } from "./GanttTimeMarks";
import { childTask, planTaskRows } from "./gantt-rows";

const PLAN_SLUG = "plan-md";

const SPEC_DOCUMENT = artifact("artifact-spec", "spec", true);

const PLAN_DOCUMENT = artifact("artifact-plan", PLAN_SLUG);

function theIssue(): IssueDetails {
  return {
    ...issueDetails(),
    artifacts: [SPEC_DOCUMENT, PLAN_DOCUMENT],
    plan_artifact_id: PLAN_DOCUMENT.id,
  };
}

/** One task as the Plan view builds it: its block node id, words and needs chips. */
function task(blockId: string, extra: Partial<TreeNode> = {}): TreeNode {
  return node({
    id: blockNodeId(PLAN_SLUG, blockId),
    text: `Task ${blockId}.`,
    type: "plan_task",
    ...extra,
  });
}

/** The node id of the plan's task `blockId`, as a task's `needs` names it. */
function taskId(blockId: string): string {
  return blockNodeId(PLAN_SLUG, blockId);
}

function needs(...ids: string[]): NodeChip[] {
  return ids.map((id) => ({
    answered: true,
    gone: false,
    label: BLOCK_ATTRIBUTE_LABELS.needs,
    localNeedId: taskId(id),
    ref: `dispatch://CORE-1/artifact/${PLAN_SLUG}#b-${id}`,
  }));
}

/** A plan blocks read with the sizes written on the blocks, not on tree nodes, each `size` item
 *  of kind `minutes` as the server answers it: a JSON number of minutes. */
function blocks(
  sizes: Readonly<Record<string, BlockAttributeValue["value"]>> = {}
): ArtifactBlock[] {
  return Object.entries(sizes).map(([id, size]) => ({
    attributes: [{ kind: "minutes", name: "size", value: size }],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type: "plan_task",
  }));
}

test("plan task rows carry their key, label, estimate and dependencies", () => {
  expect(
    planTaskRows({
      issue: theIssue(),
      blocks: blocks({ t2: 45 }),
      tasks: [
        task("t1"),
        task("t2", {
          chips: needs("t1"),
          text: "Draw the bars. Then the arrows.",
        }),
      ],
    })
  ).toEqual([
    { dependsOn: [], key: taskId("t1"), label: "Task t1." },
    { dependsOn: [taskId("t1")], estimate: 45, key: taskId("t2"), label: "Draw the bars." },
  ]);
});

// The blocks read gives a `minutes` item as a JSON number. A string, as an older server gave the
// size, is no estimate.
test("plan task blocks whose size item, of kind minutes, reads 45, 120, 90, the string 45m and the string 90, and one with no size", () => {
  const rows = planTaskRows({
    blocks: blocks({ a: 45, b: 120, c: 90, d: "45m", e: "90" }),
    issue: theIssue(),
    tasks: ["a", "b", "c", "d", "e", "f"].map((id) => task(id)),
  });
  expect(rows.map((row) => row.estimate)).toEqual([45, 120, 90, undefined, undefined, undefined]);
  expect(
    rows.flatMap((row) => (row.estimate === undefined ? [] : [estimateWords(row.estimate)]))
  ).toEqual(["45m", "2h", "1h30m"]);
});

// Check size: the `size` items of `GET /api/v1/artifacts/{id}/blocks` as `main`'s server answers
// them (`model.BlockAttributeValue`'s MarshalJSON writes a `minutes` value as a JSON number), for
// a plan written with the sizes 45m, 2h and 1h30m and a fourth task with none.
test("the size items the blocks read answers for sizes written 45m, 2h and 1h30m, and a task with none", () => {
  const answered: ArtifactBlock[] = [
    { id: "t1", attributes: [{ name: "size", value: 45, kind: "minutes" }] },
    { id: "t2", attributes: [{ name: "size", value: 120, kind: "minutes" }] },
    { id: "t3", attributes: [{ name: "size", value: 90, kind: "minutes" }] },
    { id: "t4" },
  ].map((block) => ({
    ...block,
    from: 0,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: block.id,
    type: "plan_task",
  }));
  const rows = planTaskRows({
    blocks: answered,
    issue: theIssue(),
    tasks: ["t1", "t2", "t3", "t4"].map((id) => task(id)),
  });
  expect(rows.map((row) => row.estimate)).toEqual([45, 120, 90, undefined]);
});

test("plan task blocks whose size item reads 0, 10001 and 9007199254740991", () => {
  const rows = planTaskRows({
    blocks: blocks({ a: 0, b: 10_001, c: Number.MAX_SAFE_INTEGER }),
    issue: theIssue(),
    tasks: ["a", "b", "c"].map((id) => task(id)),
  });
  expect(rows.map((row) => row.estimate)).toEqual([undefined, undefined, undefined]);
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

test("each row adapter given the same input twice, an hour apart on the clock, answers equal rows", () => {
  const reads = {
    blocks: blocks({ t2: 45 }),
    issue: theIssue(),
    tasks: [task("t1"), task("t2", { chips: needs("t1") })],
  };
  const child = childIssue("CORE-2", "in_progress");
  const childTasks = [
    timelineTask("c1", { issue_key: "CORE-2", runs: [timelineRun("implement", -2, null)] }),
    timelineTask("c2", { issue_key: "CORE-2", runs: [timelineRun("test", -4, -3)] }),
  ];
  const answers = () => ({ child: childTask(child, childTasks), plan: planTaskRows(reads) });
  try {
    setSystemTime(TIMELINE_NOW);
    const first = answers();
    setSystemTime(TIMELINE_NOW + 3_600_000);
    expect(answers()).toEqual(first);
  } finally {
    setSystemTime();
  }
});

test("a shape of no length at the axis's end is placed by its end, so it grows to the left inside its column, and one at its start by its start", () => {
  const axis = { from: 0, step: 0, ticks: [], to: 100 };
  expect(
    [0, 50, 99, 100].map((at) => {
      const style = spanStyle(axis, { from: at, to: at });
      return [style?.left, style?.right, style?.width, style?.minWidth];
    })
  ).toEqual([
    ["0%", undefined, "0%", SHAPE_MIN_WIDTH],
    ["50%", undefined, "0%", SHAPE_MIN_WIDTH],
    [undefined, "1%", "0%", SHAPE_MIN_WIDTH],
    [undefined, "0%", "0%", SHAPE_MIN_WIDTH],
  ]);
});
