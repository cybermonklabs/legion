import { expect, test } from "bun:test";

import { issueDetails } from "../decisions-filter/decisions-fixtures";
import type { NodeChip, TreeNode } from "../issue-tree";
import { BLOCK_ATTRIBUTE_LABELS, type NodeType } from "../page-words";
import { blockNodeId } from "../tree-drafts";
import { planTaskRows } from "./gantt-rows";
import {
  type GanttDependency,
  type GanttEntry,
  type GanttKind,
  type GanttLayout,
  type GanttRow,
  needsChip,
  planChart,
  planOrder,
  sizeWords,
} from "./plan-order";

/**
 * The chart's order and layout over its rows (`GanttRow`).
 *
 * A row with a place stands where the Plan view's read places it (`TreeNode.position`, given as
 * `GanttRow.place`), and the rows of one cycle the read reports (`TreeNode.cycle`) are one line.
 * A row with neither takes the walk over its dependencies of both kinds. Where a case is of the
 * Plan view's tasks, its nodes are built as `issue-tree.ts` builds them from the plan document's
 * blocks and made rows by `planTaskRows`: a task's id is `<slug>#b-<block id>` (`tree-drafts.ts`'s
 * `blockNodeId`), what it waits on is the Plan view's read's (`TreeNode.needs`, `presets.ts`'
 * `planFactsOf`), and each is named by a chip that names its target by that target's own
 * `dispatch://` address and by the tree's id of it (`NodeChip.node`, `tree-read/tree-nodes.ts`'
 * `needsChips`).
 */

const KEY = "CORE-1";
const PLAN = "plan-md";

/** The clock every chart below is laid out at. */
const NOW = Date.parse("2026-11-24T19:00:00Z");

/** One row by its key, blocked by the rows `blockedBy` names, as `extra` says otherwise. */
function row(
  key: string,
  blockedBy: readonly string[] = [],
  extra: Partial<GanttRow> = {}
): GanttRow {
  return {
    dependsOn: blockedBy.map((one): GanttDependency => ({ key: one, kind: "blocked_by" })),
    key,
    label: key,
    ...extra,
  };
}

/** `one` depending on `key` by `kind` too. */
function also(one: GanttRow, kind: GanttKind, key: string): GanttRow {
  return { ...one, dependsOn: [...one.dependsOn, { key, kind }] };
}

/** What the order draws, in order: a row by its key, a cycle by the keys in it. */
function drawn(entries: readonly GanttEntry[]): string[] {
  return entries.map((entry) =>
    entry.kind === "row"
      ? blockOf(entry.row.key)
      : `cycle ${entry.rows.map((one) => blockOf(one.key)).join(" ")}`
  );
}

/** The chart over `entries` at `NOW`. */
function chartOf(entries: readonly GanttEntry[]): GanttLayout {
  return planChart(entries, { due: undefined, now: NOW, ticks: 12, timeZone: "UTC" });
}

/** Where each planned bar of the chart over `entries` starts, in minutes after now, why a row
 *  draws none, and "cycle" for a cycle's line. */
function starts(entries: readonly GanttEntry[]): (number | string)[] {
  return chartOf(entries).rows.map((line) => {
    if (line.kind === "cycle") return "cycle";
    if (line.planned !== undefined) return (line.planned.from - NOW) / 60_000;
    return line.reason?.kind === "waits"
      ? `waits on ${blockOf(line.reason.key)}`
      : (line.reason?.kind ?? "");
  });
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

/** The chip the tree draws for one `needs` pointer of a task's block (`tree-read/tree-nodes.ts`'
 *  `needsChips`): the target's name under the attribute's own word, and the tree's id of it. */
function need(blockId: string): NodeChip {
  return {
    ...chip(taskRef(blockId), blockId),
    label: BLOCK_ATTRIBUTE_LABELS.needs,
    node: blockNodeId(PLAN, blockId),
  };
}

/** One plan task, by its block id, with the block ids of the tasks it needs, as the read answers
 *  them and as its chips name them. */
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
    ...(needs.length === 0 ? {} : { needs: needs.map((id) => blockNodeId(PLAN, id)) }),
    question: false,
    reference: taskRef(blockId),
    replaced: false,
    text: `Task ${blockId}`,
    transcluded: false,
    type,
    waiting: false,
  };
}

/** `one` holding a size of `minutes`, as the Plan view's read answers it (`TreeNode.size`). */
function sized(one: TreeNode, minutes: number): TreeNode {
  return { ...one, size: minutes };
}

/** `one` at `position` in the order the Plan view's read answers (`TreeNode.position`). */
function placed(one: TreeNode, position: number): TreeNode {
  return { ...one, position };
}

/** A plan task of the issue `issue` under this one, by its block id, as this issue's Plan view
 *  draws it: by the read's id, which holds its issue (`tree-read/tree-nodes.ts`' `treeIdOfNode`),
 *  marked with its issue, each task it needs a task of that issue's own plan. */
function otherTask(issue: string, blockId: string, needs: readonly string[] = []): TreeNode {
  const address = (id: string) => `dispatch://${issue}/artifact/${PLAN}#b-${id}`;
  const idOf = (id: string) => `${issue}/${PLAN}#${id}`;
  return {
    ...task(blockId),
    chips: needs.map((id) => ({
      ...chip(address(id), id),
      label: BLOCK_ATTRIBUTE_LABELS.needs,
      node: idOf(id),
    })),
    id: idOf(blockId),
    issue,
    ...(needs.length === 0 ? {} : { needs: needs.map(idOf) }),
    reference: address(blockId),
  };
}

/** The Plan view's rows over `tasks`, with no steps read, in the chart's order. */
function taskOrder(tasks: readonly TreeNode[]): readonly GanttEntry[] {
  return planOrder(
    planTaskRows({ issue: issueDetails(), issues: new Map(), steps: undefined, tasks })
  );
}

/** The block id a row of the plan is drawn by: the part of its key after `#b-`, for a task of
 *  another issue, drawn by the read's id, the part after its `#`, and any other key whole. */
function blockOf(id: string): string {
  const at = id.lastIndexOf("#b-");
  return at === -1 ? id.slice(id.indexOf("#") + 1) : id.slice(at + 3);
}

// The server's walk places a need just before the first task that needs it and answers that
// order (`refs.PlanOrder`), so for tasks written a, b and c, where c needs a, it places a after b.
// The page draws the order the read answers, whatever order the view hands the tasks in.
test("the read's order of three tasks written a, b and c, where c needs a, is drawn b, a, c", () => {
  const entries = planOrder([
    row("a", [], { place: 1 }),
    row("b", [], { place: 0 }),
    row("c", ["a"], { place: 2 }),
  ]);
  expect(drawn(entries)).toEqual(["b", "a", "c"]);
});

// The page holds no walk of its own for rows with a place: for the same needs, where the read
// answers places a walk from the order the tasks are handed in would not give, the page draws the
// read's.
test("the page draws the read's order where a walk of its own would give another", () => {
  const entries = planOrder([
    row("a", [], { place: 0 }),
    row("b", [], { place: 1 }),
    row("c", ["a"], { place: 2 }),
  ]);
  expect(drawn(entries)).toEqual(["a", "b", "c"]);
});

test("the tasks are drawn in the order the read answers, whatever order the view hands them in", () => {
  // Handed as the chain's last task, a free task, then the chain's first two: the read places the
  // chain first to last, then the free task.
  const entries = planOrder([
    row("t3", ["t2"], { place: 2 }),
    row("t4", [], { place: 3 }),
    row("t1", [], { place: 0 }),
    row("t2", ["t1"], { place: 1 }),
  ]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3", "t4"]);
});

test("tasks that need each other are one cycle, and nothing of theirs is a step", () => {
  const entries = planOrder([row("t1", ["t2"], { cycle: "c" }), row("t2", ["t1"], { cycle: "c" })]);
  expect(drawn(entries)).toEqual(["cycle t1 t2"]);
  expect(entries.every((entry) => entry.kind === "cycle")).toBe(true);
});

test("a cycle of three holds all three, in the order the view hands them over", () => {
  const entries = planOrder([
    row("t2", ["t1"], { cycle: "c" }),
    row("t3", ["t2"], { cycle: "c" }),
    row("t1", ["t3"], { cycle: "c" }),
  ]);
  expect(drawn(entries)).toEqual(["cycle t2 t3 t1"]);
});

test("a task that needs itself is a cycle of one, and no step", () => {
  // No task the read gives a place waits on the cycle, so its line stands after every one, as the
  // read sorts every node it gives no place.
  const entries = planOrder([row("t1", ["t1"], { cycle: "c" }), row("t2", [], { place: 0 })]);
  expect(drawn(entries)).toEqual(["t2", "cycle t1"]);
});

test("what a cycle holds up keeps its place after the cycle, and what it waits on stands before", () => {
  // The read places the first task, which the cycle needs, and the fourth, which waits on the
  // cycle, after it, and gives the cycle's tasks no place. The cycle's line stands just before the
  // first task with a place that waits on it: the first task before it and the fourth after.
  const entries = planOrder([
    row("t4", ["t2"], { place: 1 }),
    row("t2", ["t1", "t3"], { cycle: "c" }),
    row("t3", ["t2"], { cycle: "c" }),
    row("t1", [], { place: 0 }),
  ]);
  expect(drawn(entries)).toEqual(["t1", "cycle t2 t3", "t4"]);
});

test("a cycle stands before each cycle that waits on it, and after every task where nothing with a place waits on it", () => {
  // Cycle a waits on t1, cycle b on cycle a, and t5 on cycle b, which the read places after t1;
  // nothing waits on cycle c. The view hands c over first and b before a: a and b stand just
  // before t5, a first, and c after every task, t6 among them.
  const entries = planOrder([
    row("c1", ["c2"], { cycle: "c" }),
    row("c2", ["c1"], { cycle: "c" }),
    row("t1", [], { place: 0 }),
    row("b1", ["b2", "a1"], { cycle: "b" }),
    row("b2", ["b1"], { cycle: "b" }),
    row("a1", ["a2", "t1"], { cycle: "a" }),
    row("a2", ["a1"], { cycle: "a" }),
    row("t5", ["b1"], { place: 1 }),
    row("t6", [], { place: 2 }),
  ]);
  expect(drawn(entries)).toEqual(["t1", "cycle a1 a2", "cycle b1 b2", "t5", "t6", "cycle c1 c2"]);
});

test("a task whose needs names a task the plan does not hold waits on nothing", () => {
  // The dependency names a key no row has: the row's bar starts where the rows it does depend on
  // have ended, and the bar of the row that depends on nothing else at now.
  const entries = planOrder([
    row("t2", ["t9"], { estimate: 30, place: 0 }),
    row("t3", ["t1", "t9"], { estimate: 30, place: 2 }),
    row("t1", [], { estimate: 30, place: 1 }),
  ]);
  expect(drawn(entries)).toEqual(["t2", "t1", "t3"]);
  expect(starts(entries)).toEqual([0, 0, 30]);
});

test("a chip that is no needs pointer is no need, whatever it names", () => {
  // The chip a task's own words earn, which names a document and no block of it
  // (`tree-drafts.ts`'s `addDocumentChips`); a chip naming a block of another document whose
  // block id a task of this plan also has; and a chip naming a task of this plan that the
  // task's words cite and its `needs` do not. None of them says "needs", so none is one: the
  // task's row depends on nothing and its bar starts at now, though both tasks stand above it.
  const cited = sized(task("t1"), 30);
  const needing: TreeNode = {
    ...sized(placed(task("t2"), 2), 30),
    chips: [
      chip(`dispatch://${KEY}/artifact/${PLAN}`, "The plan"),
      chip(`dispatch://${KEY}/spec#b-r1`, "A statement"),
      chip(taskRef("t1"), "Task t1"),
    ],
  };
  const entries = taskOrder([needing, sized(placed(task("r1"), 1), 30), placed(cited, 0)]);
  expect(drawn(entries)).toEqual(["t1", "r1", "t2"]);
  const last = entries.at(-1);
  expect(
    [starts(entries).at(-1), last?.kind === "row" ? last.row.dependsOn : undefined],
    "where the last bar starts, and what its row depends on"
  ).toEqual([0, []]);
  expect(needsChip(needing, cited)).toBeUndefined();
});

test("a node that is no plan task needs nothing and holds nothing up", () => {
  // A requirement among the tasks, which the read gives no place, stands after every task that
  // has one. It names t1 as a need and t1 names it, which between two tasks would be a cycle.
  const entries = taskOrder([
    sized(task("r1", ["t1"], "requirement"), 30),
    sized(placed(task("t2", ["t1"]), 1), 30),
    sized(placed(task("t1", ["r1"]), 0), 30),
  ]);
  expect(drawn(entries)).toEqual(["t1", "t2", "r1"]);
  expect(starts(entries)).toEqual([0, 30, 0]);
});

// The filter's view hands a task over once for each statement it serves, and the plan holds it
// once: its second statement is its "Also under" chip.
test("a task the view hands over under two statements is one step, at the place the read gives it", () => {
  const twice = row("t1", [], { place: 0 });
  const entries = planOrder([
    row("t3", ["t1"], { place: 2 }),
    twice,
    row("t2", [], { place: 1 }),
    twice,
  ]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3"]);
});

test("a plan with no tasks draws nothing", () => {
  expect(planOrder([])).toEqual([]);
});

// R5 of dispatch://INFRA-5519: rows with neither a place nor a cycle, as issue rows are, take the
// walk `planOrder` held on `main` over the dependencies of both kinds. It starts from each row no
// other row depends on, in the order they are handed over, and places what a row depends on above
// it first, so a chain reads down the page and a row that depends on nothing stands just above the
// first row that depends on it.
test("rows with no place walk as on main, over both kinds", () => {
  const handed = planOrder([
    row("t3", ["t2"]),
    row("t4"),
    row("t1"),
    also(row("t2"), "merge_after", "t1"),
  ]);
  expect(drawn(handed), "a row stands after every row it depends on").toEqual([
    "t1",
    "t2",
    "t3",
    "t4",
  ]);
  // Written a to e: d merges after c, which is blocked by b, and e is blocked by a. The walk
  // starts from d and places c and b above it, then from e and places a above it.
  const entries = planOrder([
    row("a"),
    row("b"),
    row("c", ["b"]),
    also(row("d"), "merge_after", "c"),
    row("e", ["a"]),
  ]);
  expect(drawn(entries)).toEqual(["b", "c", "d", "a", "e"]);
  const twice = planOrder([row("t2", ["t1"]), row("t3", ["t1"]), row("t1")]);
  expect(drawn(twice), "a row two rows depend on stands before both").toEqual(["t1", "t2", "t3"]);
});

test("rows with no place that depend on each other are one cycle", () => {
  expect(drawn(planOrder([also(row("t1"), "merge_after", "t2"), row("t2", ["t1"])]))).toEqual([
    "cycle t1 t2",
  ]);
  expect(drawn(planOrder([row("t1", ["t3"]), row("t2", ["t1"]), row("t3", ["t2"])]))).toEqual([
    "cycle t1 t2 t3",
  ]);
  expect(drawn(planOrder([row("t1", ["t1"]), row("t2")])), "a row that depends on itself").toEqual([
    "cycle t1",
    "t2",
  ]);
  // What the cycle holds up stands after it, and what it waits on before.
  expect(
    drawn(planOrder([row("t4", ["t2"]), row("t2", ["t1", "t3"]), row("t3", ["t2"]), row("t1")]))
  ).toEqual(["t1", "cycle t2 t3", "t4"]);
});

// R5: each group of the walk stands just before the first row with a place that depends on it,
// directly or through other rows of the walk, and in the walk's order there; a group no row with a
// place depends on stands after every row with a place, in the walk's order.
test("a walk group no placed row depends on stands after every placed row", () => {
  const entries = planOrder([
    row("w1", ["w0"]),
    row("p0", [], { place: 0 }),
    row("p2", [], { place: 2 }),
    row("p1", ["w2"], { place: 1 }),
    row("w2", ["w3"]),
    row("w3"),
    row("w0"),
  ]);
  expect(drawn(entries)).toEqual(["p0", "w3", "w2", "p1", "p2", "w0", "w1"]);
});

// A group of the walk that a cycle of the caller depends on stands just before that cycle's line,
// wherever the line stands, so the row stands above every row it holds up.
test("a walk group a cycle depends on stands just before the cycle's line", () => {
  const anchored = planOrder([
    row("p0", [], { place: 0 }),
    row("c1", ["c2", "w1"], { cycle: "c" }),
    row("c2", ["c1"], { cycle: "c" }),
    row("p1", ["c1"], { place: 1 }),
    row("w1"),
  ]);
  expect(drawn(anchored), "the cycle stands before p1, which waits on it").toEqual([
    "p0",
    "w1",
    "cycle c1 c2",
    "p1",
  ]);
  const after = planOrder([
    row("p0", [], { place: 0 }),
    row("c1", ["c2", "w1"], { cycle: "c" }),
    row("c2", ["c1"], { cycle: "c" }),
    row("w2"),
    row("w1"),
  ]);
  expect(drawn(after), "no placed row waits on the cycle, which stands after every place").toEqual([
    "p0",
    "w1",
    "cycle c1 c2",
    "w2",
  ]);
});

// The chart of time: each planned bar starts where every row it is blocked by ends. What a task
// needs is the Plan view's read's alone (`TreeNode.needs`): these tasks carry no chip, so no chip
// names a task they need, and each bar still starts where the tasks the read names end.
test("a bar starts where every task the read says it needs has ended, though no chip names one", () => {
  // A task with its chips left out.
  const unchipped = (one: TreeNode): TreeNode => ({ ...one, chips: [] });
  const entries = taskOrder([
    sized(placed(task("t1"), 0), 30),
    unchipped(sized(placed(task("t2", ["t1"]), 1), 30)),
    unchipped(sized(placed(task("t3", ["t1"]), 2), 30)),
    unchipped(sized(placed(task("t4", ["t2", "t3"]), 3), 60)),
  ]);
  expect(drawn(entries)).toEqual(["t1", "t2", "t3", "t4"]);
  expect(starts(entries), "where each bar starts, in minutes after now").toEqual([0, 30, 30, 60]);
  // Each row's dependencies are what the arrows between the bars are drawn from.
  expect(
    chartOf(entries).arrows.map((arrow) => `${blockOf(arrow.from)} ${blockOf(arrow.to)}`),
    "what each bar needs"
  ).toEqual(["t1 t2", "t1 t3", "t2 t4", "t3 t4"]);
});

test("a cycle is one row of the chart at its place, and what waits on it starts after it", () => {
  const entries = planOrder([
    row("t4", ["t3"], { estimate: 30, place: 1 }),
    row("t2", ["t3", "t1"], { cycle: "c", estimate: 30 }),
    row("t3", ["t2"], { cycle: "c", estimate: 30 }),
    row("t1", [], { estimate: 30, place: 0 }),
  ]);
  // t3 plans from now, its dependency inside the cycle skipped, and ends 30 minutes on.
  expect(drawn(entries)).toEqual(["t1", "cycle t2 t3", "t4"]);
  expect(starts(entries)).toEqual([0, "cycle", 30]);
  // The row that waits on the cycle depends on the task of it that it needs.
  const last = entries.at(-1);
  expect(last?.kind === "row" ? last.row.dependsOn.map((one) => one.key) : []).toEqual(["t3"]);
});

test("a plan with no tasks is a chart with no rows", () => {
  const layout = chartOf([]);
  expect(layout.rows).toEqual([]);
  expect(layout.arrows).toEqual([]);
  expect([layout.axis.from, layout.axis.to], "now, drawn one hour long").toEqual([
    NOW,
    NOW + 60 * 60_000,
  ]);
});

// Every size the page draws is written by one function: minutes below an hour, and from an hour
// on whole hours and the minutes left.
test("a size reads in minutes below an hour, and in hours and minutes from there", () => {
  expect([5, 45, 60, 90, 600].map(sizeWords)).toEqual([
    "5 min",
    "45 min",
    "1 h",
    "1 h 30 min",
    "10 h",
  ]);
});

// R26: a bar is as long as its task's size, on the one time axis of the whole chart, and starts
// where every task it needs has ended, which their sizes decide. A task with no size has no known
// end, so it draws no planned bar and says so, and a task that needs it waits on it and draws none
// either (dispatch://INFRA-5519 R2). The axis spans each bar drawn and now.
test("a bar is as long as its task's size and starts where the tasks it needs end", () => {
  const layout = chartOf(
    taskOrder([
      placed(sized(task("t1"), 90), 0),
      placed(sized(task("t2", ["t1"]), 45), 1),
      placed(task("t3", ["t1"]), 2),
      placed(sized(task("t4", ["t2", "t3"]), 60), 3),
    ])
  );
  expect(
    layout.rows.map((line) => {
      if (line.kind === "cycle") return ["cycle"];
      const { planned, reason, row: drawnRow } = line;
      return planned === undefined
        ? [blockOf(drawnRow.key), reason?.kind === "waits" ? blockOf(reason.key) : reason?.kind]
        : [
            blockOf(drawnRow.key),
            (planned.from - NOW) / 60_000,
            (planned.to - planned.from) / 60_000,
          ];
    })
  ).toEqual([
    ["t1", 0, 90],
    ["t2", 90, 45],
    ["t3", "no-estimate"],
    ["t4", "t3"],
  ]);
  expect([layout.axis.from, layout.axis.to], "from now to the last bar's end").toEqual([
    NOW,
    NOW + 135 * 60_000,
  ]);
});

// R19 and R26: on an issue with issues under it the read answers their tasks beside the issue's
// own, each at its place in the one order of the whole tree, and the page draws them all in it.
// Here each issue writes `a`, `b`, `c` and `c` needs `a`: the read places `a` just before `c`, on
// the child's own page and inside the parent's plan, where the child's tasks stand after the
// parent's own. The places leave room for each issue's start and done, which the read places too
// and the view hands over as no task.
test("a parent's own tasks and its children's stand in the order the read answers, each chain as on its own page", () => {
  const own = [
    sized(placed(task("a"), 2), 30),
    sized(placed(task("b"), 1), 30),
    sized(placed(task("c", ["a"]), 3), 30),
  ];
  expect(drawn(taskOrder(own))).toEqual(["b", "a", "c"]);
  const childsPage = [placed(task("xa"), 2), placed(task("xb"), 1), placed(task("xc", ["xa"]), 3)];
  expect(drawn(taskOrder(childsPage))).toEqual(["xb", "xa", "xc"]);
  const parent = [
    ...own,
    placed(otherTask("CORE-2", "xa"), 6),
    placed(otherTask("CORE-2", "xb"), 5),
    placed(otherTask("CORE-2", "xc", ["xa"]), 7),
  ];
  expect(drawn(taskOrder(parent))).toEqual(["b", "a", "c", "xb", "xa", "xc"]);
  // The issue's own task starts where the task it needs ends; a task of another issue has no
  // start the chart knows (dispatch://INFRA-5519 R6), so it draws no planned bar, and it depends
  // on the task of its own issue it needs.
  expect(starts(taskOrder(parent))).toEqual([
    0,
    0,
    30,
    "start-unknown",
    "start-unknown",
    "start-unknown",
  ]);
  const last = taskOrder(parent).at(-1);
  expect(last?.kind === "row" ? last.row.dependsOn.map((one) => one.key) : []).toEqual([
    `CORE-2/${PLAN}#xa`,
  ]);
});

// R19 (2): a block id is unique inside one document alone, and every plan names its tasks `t1`,
// `t2`, so two issues under one parent can each write a `t1`. Each is drawn by the read's id,
// which holds its issue, so the two stand as two rows, and the `t1` a task of CORE-3 needs is
// CORE-3's own: its row depends on CORE-3's `t1` and not on CORE-2's.
test("two children's tasks of one block id are two steps, and a need names the task of its own issue", () => {
  const second = placed(sized(otherTask("CORE-2", "t1"), 120), 1);
  const third = placed(sized(otherTask("CORE-3", "t1"), 30), 3);
  const needing = placed(sized(otherTask("CORE-3", "t2", ["t1"]), 15), 4);
  const entries = taskOrder([second, third, needing]);
  expect(
    entries.map((entry) => (entry.kind === "row" ? entry.row.key : "cycle")),
    "the rows, each by its own id"
  ).toEqual([`CORE-2/${PLAN}#t1`, `CORE-3/${PLAN}#t1`, `CORE-3/${PLAN}#t2`]);
  expect(needsChip(needing, third)?.ref, "the need on CORE-3's t1").toBe(
    `dispatch://CORE-3/artifact/${PLAN}#b-t1`
  );
  expect(needsChip(needing, second), "a need on CORE-2's t1").toBeUndefined();
  const last = entries.at(-1);
  expect(
    [starts(entries).at(-1), last?.kind === "row" ? last.row.dependsOn.map((one) => one.key) : []],
    "CORE-3's t2 draws no planned bar, and what it depends on"
  ).toEqual(["start-unknown", [`CORE-3/${PLAN}#t1`]]);
});
