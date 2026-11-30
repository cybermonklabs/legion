import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { StepTask } from "@legion/contracts";

import type { IssueDetails, IssueSteps, StepRecord } from "../../../api/types";
import { artifact, issueDetails } from "../decisions-filter/decisions-fixtures";
import type { TreeNode } from "../issue-tree";
import { PLAN_WORDS } from "../page-words";
import { blockNodeId } from "../tree-drafts";
import { axisTicksFor } from "./GanttChart";
import { type GanttIssue, issueRows, planTaskRows } from "./gantt-rows";
import {
  type GanttLayout,
  type GanttOptions,
  type GanttReason,
  type GanttRow,
  type GanttSpan,
  planChart,
  planOrder,
} from "./plan-order";

/**
 * The Gantt chart's rows and layout (dispatch://INFRA-5519, check v-gantt): rows made by the two
 * adapters (`planTaskRows`, `issueRows`) and laid out by `planOrder` and `planChart`, with a fixed
 * clock and the reader's zone America/Los_Angeles, and 12 ticks allowed unless a case says
 * otherwise.
 *
 * A case written once for both adapters (`Sketch`) is drawn from issue rows, whose start and
 * estimate the caller gives by key and whose end is the issue's close, and from plan tasks, whose
 * start and end come from Legion's step records: a running record for a start with no end, and a
 * passed merge record for an end. Both must draw the same shapes for the same times. A case of
 * merge after is drawn from issue rows alone, since a plan task depends on nothing by that kind.
 */

const ZONE = "America/Los_Angeles";
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/** The clock of the cases on 2026-11-24: 19:00 UTC, 11:00 in Los Angeles. */
const NOW = Date.parse("2026-11-24T19:00:00Z");

/** `hhmm` on 2026-11-24 UTC as the server writes an instant. */
function clock(hhmm: string): string {
  return `2026-11-24T${hhmm}:00Z`;
}

/** `hhmm` on 2026-11-24 UTC as the chart's times read here (`iso`). */
function t(hhmm: string): string {
  return `2026-11-24T${hhmm}:00.000Z`;
}

function iso(at: number): string {
  return new Date(at).toISOString();
}

const PLAN_SLUG = "plan-md";
const SPEC_DOCUMENT = artifact("artifact-spec", "spec", true);
const PLAN_DOCUMENT = artifact("artifact-plan", PLAN_SLUG);

/** The issue's read: its spec and its plan, the plan named as its plan document, open unless
 *  `closedAt` is given. */
function theIssue(closedAt: string | null = null): IssueDetails {
  return {
    ...issueDetails(),
    artifacts: [SPEC_DOCUMENT, PLAN_DOCUMENT],
    closed_at: closedAt,
    plan_artifact_id: PLAN_DOCUMENT.id,
  };
}

/** One plan task of the issue's plan document, by its block id, as the Plan view hands it over:
 *  its words, and what `extra` gives it of the read (`size`, `needs`, `position`, `cycle`,
 *  `issue`, `neededIssues`). */
function task(blockId: string, extra: Partial<TreeNode> = {}): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    id: blockNodeId(PLAN_SLUG, blockId),
    question: false,
    replaced: false,
    text: `Task ${blockId}.`,
    transcluded: false,
    type: "plan_task",
    waiting: false,
    ...extra,
  };
}

/** The node id of the plan's task `blockId`, as a task's `needs` names it. */
function taskId(blockId: string): string {
  return blockNodeId(PLAN_SLUG, blockId);
}

/** One step record of Legion's task `task`, as the steps read answers it. */
function record(
  task: string,
  kind: StepRecord["kind"],
  startedAt: string | null,
  endedAt: string | null,
  result: StepRecord["result"]
): StepRecord {
  return {
    agent: "legion-core-1-implementer",
    attempt: 1,
    ended_at: endedAt,
    experiment: null,
    generation: 1,
    id: `${task} ${kind} ${startedAt ?? ""} ${endedAt ?? ""}`,
    issue: "CORE-1",
    kind,
    model: "anthropic/claude-opus-5-5",
    rating: null,
    rating_reason: null,
    report: null,
    result,
    returned_to: null,
    role: kind === "merge" ? "merger" : "implementer",
    session: "session-1",
    started_at: startedAt,
    step: kind === "step" ? 1 : 0,
    task,
    type: kind === "step" ? "implementation" : "",
    variant: null,
  };
}

/** The issue's steps read, holding `tasks` in their order. */
function steps(...tasks: StepTask[]): IssueSteps {
  return { issue: "CORE-1", tasks };
}

/**
 * A steps read captured from production into `steps-fixtures/<key>.json` on 2026-11-30 with
 * `dispatch api --path /api/v1/issues/<key>/steps`: INFRA-3863 (a step, a retro and a passed merge
 * record, on an issue closed at 2026-11-30T10:35:09.317635Z, read with `dispatch api --path
 * /api/v1/issues/INFRA-3863`), INFRA-5519 (a task `chart` still running, and a `default` that
 * stopped), INFRA-4116 (one task, running) and INFRA-6646 (no task).
 */
function capturedSteps(key: string): IssueSteps {
  return JSON.parse(readFileSync(join(import.meta.dir, "steps-fixtures", `${key}.json`), "utf8"));
}

/** The Legion task `id` of a captured steps read. */
function capturedTask(read: IssueSteps, id: string): StepTask {
  const found = read.tasks?.find((one) => one.task === id);
  if (found === undefined) throw new Error(`the read of ${read.issue} holds no task ${id}`);
  return found;
}

/** INFRA-3863's close, as `dispatch api --path /api/v1/issues/INFRA-3863` read it on 2026-11-30. */
const INFRA_3863_CLOSED = "2026-11-30T10:35:09.317635Z";

/** The clock of the cases over the reads captured on 2026-11-30: after each of them. */
const CAPTURED_NOW = Date.parse("2026-11-30T14:00:00Z");

/** One issue as an issue listing row gives it to `issueRows`: open, blocked by nothing, and with
 *  no `merge_after` member, unless `extra` says otherwise. */
function issue(key: string, extra: Partial<GanttIssue> = {}): GanttIssue {
  return { blocked_by: [], closed_at: null, key, title: `Issue ${key}`, ...extra };
}

/** The chart over `rows` in `planOrder`'s order, at `NOW` in Los Angeles with 12 ticks allowed and
 *  no due date, unless `options` says otherwise. */
function chartOf(rows: readonly GanttRow[], options: Partial<GanttOptions> = {}): GanttLayout {
  return planChart(planOrder(rows), {
    due: undefined,
    now: NOW,
    ticks: 12,
    timeZone: ZONE,
    ...options,
  });
}

type Times = readonly [string, string];

/** What the chart draws of one row: each shape from and to, its known end and why it draws no
 *  planned bar. */
interface Drawn {
  readonly actual?: Times;
  readonly end?: string;
  readonly overrun?: Times;
  readonly planned?: Times;
  readonly reason?: string;
  readonly wait?: Times;
}

function times(span: GanttSpan | undefined): Times | undefined {
  return span === undefined ? undefined : [iso(span.from), iso(span.to)];
}

/** Each row's label by its key, cycles' rows among them. */
function labelsOf(layout: GanttLayout): ReadonlyMap<string, string> {
  return new Map(
    layout.rows.flatMap((line) =>
      (line.kind === "row" ? [line.row] : line.rows).map((row): [string, string] => [
        row.key,
        row.label,
      ])
    )
  );
}

/** A reason as the row's track says it: its issue's mark, "Waits on" and the label of the row
 *  waited on, or "No estimate". */
function reasonWords(reason: GanttReason, labels: ReadonlyMap<string, string>): string {
  if (reason.kind === "waits") return `waits on ${labels.get(reason.key) ?? reason.key}`;
  return reason.kind;
}

/** What the chart draws of each row that is no cycle, by the row's label. */
function drawing(layout: GanttLayout): Record<string, Drawn> {
  const labels = labelsOf(layout);
  const drawn: Record<string, Drawn> = {};
  for (const line of layout.rows) {
    if (line.kind === "cycle") continue;
    drawn[line.row.label] = {
      actual: times(line.actual),
      end: line.end === undefined ? undefined : iso(line.end),
      overrun: times(line.overrun),
      planned: times(line.planned),
      reason: line.reason === undefined ? undefined : reasonWords(line.reason, labels),
      wait: times(line.wait),
    };
  }
  return drawn;
}

/** Each arrow the chart draws, by the labels of its two rows. */
function links(layout: GanttLayout) {
  const labels = labelsOf(layout);
  return layout.arrows.map((arrow) => ({
    at: [iso(arrow.fromAt), iso(arrow.toAt)],
    kind: arrow.kind,
    link: `${labels.get(arrow.from)} > ${labels.get(arrow.to)}`,
    warning: arrow.warning,
  }));
}

/** What the chart lists, in order: each row by its label, each cycle by its rows' labels. */
function order(layout: GanttLayout): string[] {
  return layout.rows.map((line) =>
    line.kind === "row" ? line.row.label : `cycle ${line.rows.map((row) => row.label).join(" ")}`
  );
}

/** One row of a case written once for both adapters: its label, its estimate in minutes, its
 *  actual start and end as `hhmm` on 2026-11-24 UTC, and the labels of the rows it is blocked by
 *  and merges after. */
interface Sketch {
  readonly blockedBy?: readonly string[];
  readonly end?: string;
  readonly estimate?: number;
  readonly label: string;
  readonly mergesAfter?: readonly string[];
  readonly start?: string;
}

const issueKey = (label: string): string => `CORE-${label}`;
const blockOf = (label: string): string => label.toLowerCase();

/** The sketch's rows as `issueRows` makes them: each an issue titled by its label, its close its
 *  end, and its start and estimate given by key. */
function asIssues(sketches: readonly Sketch[]): readonly GanttRow[] {
  return issueRows(
    sketches.map((one) => ({
      blocked_by: (one.blockedBy ?? []).map(issueKey),
      closed_at: one.end === undefined ? null : clock(one.end),
      key: issueKey(one.label),
      ...(one.mergesAfter === undefined ? {} : { merge_after: one.mergesAfter.map(issueKey) }),
      title: one.label,
    })),
    new Map(
      sketches.map((one) => [
        issueKey(one.label),
        {
          ...(one.estimate === undefined ? {} : { estimate: one.estimate }),
          ...(one.start === undefined ? {} : { start: Date.parse(clock(one.start)) }),
        },
      ])
    )
  );
}

/** The sketch's rows as `planTaskRows` makes them: each a task of the open issue's plan whose
 *  words are its label and whose size is its estimate, each with a Legion task of its own block id
 *  where it has times: a running step record from its start, or a passed merge record that ends
 *  at its end. */
function asTasks(sketches: readonly Sketch[]): readonly GanttRow[] {
  return planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: steps(
      ...sketches.flatMap((one): StepTask[] => {
        const id = blockOf(one.label);
        const start = one.start === undefined ? null : clock(one.start);
        if (one.end !== undefined) {
          return [{ steps: [record(id, "merge", start, clock(one.end), "passed")], task: id }];
        }
        return start === null ? [] : [{ steps: [record(id, "step", start, null, "")], task: id }];
      })
    ),
    tasks: sketches.map((one) =>
      task(blockOf(one.label), {
        text: one.label,
        ...(one.estimate === undefined ? {} : { size: one.estimate }),
        ...(one.blockedBy === undefined
          ? {}
          : { needs: one.blockedBy.map((label) => taskId(blockOf(label))) }),
      })
    ),
  });
}

/** The chart of a case written once, drawn from each adapter's rows. */
function bothCharts(sketches: readonly Sketch[]): readonly GanttLayout[] {
  return [chartOf(asIssues(sketches)), chartOf(asTasks(sketches))];
}

// R1: each adapter's rows carry the key, the label, the estimate, the actual times and the
// dependencies; an issue's `blocked_by` and `merge_after` give one kind each, and a plan task's
// needs, of tasks and of issues, are blocked by.
test("rows of both adapters carry their key, label, estimate, times and dependencies of both kinds", () => {
  expect(
    issueRows(
      [
        issue("CORE-5", {
          blocked_by: ["CORE-3"],
          closed_at: clock("18:00"),
          merge_after: ["CORE-4"],
          title: "Ship the chart",
        }),
      ],
      new Map([["CORE-5", { estimate: 90, start: Date.parse(clock("17:00")) }]])
    )
  ).toEqual([
    {
      dependsOn: [
        { key: "CORE-3", kind: "blocked_by" },
        { key: "CORE-4", kind: "merge_after" },
      ],
      end: Date.parse(clock("18:00")),
      estimate: 90,
      key: "CORE-5",
      label: "Ship the chart",
      start: Date.parse(clock("17:00")),
    },
  ]);
  expect(
    planTaskRows({
      issue: theIssue(),
      issues: new Map([["CORE-9", issue("CORE-9", { title: "The needed issue" })]]),
      steps: steps({
        steps: [record("t2", "step", clock("17:00"), null, "")],
        task: "t2",
      }),
      tasks: [
        task("t1", { position: 0 }),
        task("t2", {
          cycle: "c",
          needs: [taskId("t1")],
          neededIssues: ["CORE-9"],
          size: 45,
          text: "Draw the bars. Then the arrows.",
        }),
      ],
    })
  ).toEqual([
    { dependsOn: [], key: taskId("t1"), label: "Task t1.", place: 0 },
    {
      cycle: "c",
      dependsOn: [
        { key: taskId("t1"), kind: "blocked_by" },
        { key: "CORE-9", kind: "blocked_by" },
      ],
      estimate: 45,
      key: taskId("t2"),
      label: "Draw the bars.",
      start: Date.parse(clock("17:00")),
    },
    { dependsOn: [], key: "CORE-9", label: "The needed issue" },
  ]);
});

// R1: an adapter is a function of its input alone.
test("each adapter given the same input twice answers equal rows", () => {
  const sketch: readonly Sketch[] = [
    { estimate: 60, label: "Y", start: "17:00" },
    { blockedBy: ["Y"], estimate: 30, label: "X" },
  ];
  expect(asIssues(sketch)).toEqual(asIssues(sketch));
  expect(asTasks(sketch)).toEqual(asTasks(sketch));
});

test("issue rows that carry `blocked_by` and `merge_after`", () => {
  const layout = chartOf(
    issueRows(
      [
        issue("CORE-1", { title: "Y" }),
        issue("CORE-2", { blocked_by: ["CORE-1"], title: "X" }),
        issue("CORE-3", { merge_after: ["CORE-1"], title: "W" }),
      ],
      new Map([
        ["CORE-1", { estimate: 60 }],
        ["CORE-2", { estimate: 30 }],
        ["CORE-3", { estimate: 30 }],
      ])
    )
  );
  expect(links(layout)).toEqual([
    { at: [t("20:00"), t("20:00")], kind: "blocked_by", link: "Y > X", warning: false },
    { at: [t("20:00"), t("20:00")], kind: "merge_after", link: "Y > W", warning: false },
  ]);
});

// R1: an issue read with no `merge_after` member gives no merge-after dependency.
test("one issue row that carries no `merge_after` member", () => {
  const [row] = issueRows(
    [issue("CORE-2", { blocked_by: ["CORE-1"] })],
    new Map([["CORE-2", { estimate: 30 }]])
  );
  expect(row?.dependsOn).toEqual([{ key: "CORE-1", kind: "blocked_by" }]);
  const layout = chartOf(
    issueRows(
      [issue("CORE-1", { title: "Y" }), issue("CORE-2", { blocked_by: ["CORE-1"], title: "X" })],
      new Map([
        ["CORE-1", { estimate: 60 }],
        ["CORE-2", { estimate: 30 }],
      ])
    )
  );
  expect(layout.arrows.map((arrow) => arrow.kind)).toEqual(["blocked_by"]);
});

test("a closed issue row with an actual start and a close", () => {
  const layout = chartOf(
    issueRows(
      [issue("CORE-1", { closed_at: clock("18:30"), title: "Y" })],
      new Map([["CORE-1", { start: Date.parse(clock("17:00")) }]])
    )
  );
  expect(drawing(layout)).toEqual({
    Y: { actual: [t("17:00"), t("18:30")], end: t("18:30"), reason: "no-estimate" },
  });
});

// R1: a dependency on a key that no row has is no dependency.
test("a dependency on a key that no row has draws no arrow and plans as if absent", () => {
  for (const layout of bothCharts([{ blockedBy: ["Gone"], estimate: 30, label: "X" }])) {
    expect(drawing(layout)).toEqual({ X: { end: t("19:30"), planned: [t("19:00"), t("19:30")] } });
    expect(layout.arrows).toEqual([]);
  }
  const layout = chartOf([
    {
      dependsOn: [
        { key: "nobody", kind: "blocked_by" },
        { key: "nobody", kind: "merge_after" },
      ],
      estimate: 30,
      key: "x",
      label: "X",
    },
  ]);
  expect(drawing(layout)).toEqual({ X: { end: t("19:30"), planned: [t("19:00"), t("19:30")] } });
  expect(layout.arrows).toEqual([]);
});

// R2: the planned bar of X starts at Y's end, and the arrow runs from that end to X's start.
test("X blocked by Y, open, with the planned end of Y after now", () => {
  for (const layout of bothCharts([
    { estimate: 60, label: "Y", start: "18:30" },
    { blockedBy: ["Y"], estimate: 30, label: "X" },
  ])) {
    expect(drawing(layout)).toEqual({
      X: { end: t("20:00"), planned: [t("19:30"), t("20:00")] },
      Y: { actual: [t("18:30"), t("19:00")], end: t("19:30"), planned: [t("18:30"), t("19:30")] },
    });
    expect(links(layout)).toEqual([
      { at: [t("19:30"), t("19:30")], kind: "blocked_by", link: "Y > X", warning: false },
    ]);
  }
});

// R2: merge after moves no start; a wait line runs from X's planned end to Y's end, and the arrow
// ends there.
test("X merges after Y, with Y's planned end after X's", () => {
  const layout = chartOf(
    asIssues([
      { estimate: 120, label: "Y" },
      { estimate: 30, label: "X", mergesAfter: ["Y"] },
    ])
  );
  expect(drawing(layout)).toEqual({
    X: { end: t("21:00"), planned: [t("19:00"), t("19:30")], wait: [t("19:30"), t("21:00")] },
    Y: { end: t("21:00"), planned: [t("19:00"), t("21:00")] },
  });
  expect(links(layout)).toEqual([
    { at: [t("21:00"), t("21:00")], kind: "merge_after", link: "Y > X", warning: false },
  ]);
});

// R3: X started while Y was still to end: the arrow runs back to X's actual start, in the warning
// colour.
test("X started before Y ended (blocked by)", () => {
  for (const layout of bothCharts([
    { end: "18:30", estimate: 60, label: "Y", start: "17:00" },
    { blockedBy: ["Y"], estimate: 60, label: "X", start: "18:00" },
  ])) {
    expect(drawing(layout)).toEqual({
      X: { actual: [t("18:00"), t("19:00")], end: t("19:00"), planned: [t("18:00"), t("19:00")] },
      Y: { actual: [t("17:00"), t("18:30")], end: t("18:30"), planned: [t("17:00"), t("18:00")] },
    });
    expect(links(layout)).toEqual([
      { at: [t("18:30"), t("18:00")], kind: "blocked_by", link: "Y > X", warning: true },
    ]);
  }
});

test("X ended before Y ended (merge after)", () => {
  const layout = chartOf(
    asIssues([
      { end: "18:30", label: "Y", start: "17:00" },
      { end: "18:00", label: "X", mergesAfter: ["Y"], start: "17:00" },
    ])
  );
  expect(drawing(layout)).toEqual({
    X: { actual: [t("17:00"), t("18:00")], end: t("18:00"), reason: "no-estimate" },
    Y: { actual: [t("17:00"), t("18:30")], end: t("18:30"), reason: "no-estimate" },
  });
  expect(links(layout)).toEqual([
    { at: [t("18:30"), t("18:00")], kind: "merge_after", link: "Y > X", warning: true },
  ]);
});

test("X ended after Y ended (each kind)", () => {
  const blocked: readonly Sketch[] = [
    { end: "18:00", label: "Y", start: "17:00" },
    { blockedBy: ["Y"], end: "18:40", label: "X", start: "18:10" },
  ];
  for (const layout of bothCharts(blocked)) {
    expect(links(layout)).toEqual([
      { at: [t("18:00"), t("18:10")], kind: "blocked_by", link: "Y > X", warning: false },
    ]);
  }
  const merging = chartOf(
    asIssues([
      { end: "18:00", label: "Y", start: "17:00" },
      { end: "18:20", label: "X", mergesAfter: ["Y"], start: "17:30" },
    ])
  );
  expect(links(merging)).toEqual([
    { at: [t("18:00"), t("18:20")], kind: "merge_after", link: "Y > X", warning: false },
  ]);
});

// R2: an open row past its planned end draws the overrun from that end to now, and its end is
// now.
test("X open past its planned end", () => {
  for (const layout of bothCharts([{ estimate: 60, label: "X", start: "17:00" }])) {
    expect(drawing(layout)).toEqual({
      X: {
        actual: [t("17:00"), t("19:00")],
        end: t("19:00"),
        overrun: [t("18:00"), t("19:00")],
        planned: [t("17:00"), t("18:00")],
      },
    });
  }
});

// R2 and Reading 9: Y has no estimate, so its end is not known; X waits on it and names it.
test("Y with no estimate and X blocked by Y", () => {
  for (const layout of bothCharts([
    { label: "Y" },
    { blockedBy: ["Y"], estimate: 30, label: "X" },
  ])) {
    expect(drawing(layout)).toEqual({
      X: { reason: "waits on Y" },
      Y: { reason: "no-estimate" },
    });
    expect(layout.arrows).toEqual([]);
  }
});

// R6: an issue a task needs is a row of its own, open with no end known.
test("X blocked by an open issue row", () => {
  const layout = chartOf(
    planTaskRows({
      issue: theIssue(),
      issues: new Map([["CORE-9", issue("CORE-9", { title: "The open issue" })]]),
      steps: steps(),
      tasks: [task("x", { neededIssues: ["CORE-9"], size: 30, text: "X" })],
    })
  );
  expect(drawing(layout)).toEqual({
    "The open issue": { reason: "no-estimate" },
    X: { reason: "waits on The open issue" },
  });
  expect(layout.arrows).toEqual([]);
  expect(
    drawing(chartOf(asIssues([{ label: "Y" }, { blockedBy: ["Y"], estimate: 30, label: "X" }]))).X
  ).toEqual({ reason: "waits on Y" });
});

test("X started, blocked by an open Y", () => {
  for (const layout of bothCharts([
    { estimate: 120, label: "Y", start: "18:00" },
    { blockedBy: ["Y"], estimate: 30, label: "X", start: "18:30" },
  ])) {
    expect(drawing(layout)).toEqual({
      X: { actual: [t("18:30"), t("19:00")], end: t("19:00"), planned: [t("18:30"), t("19:00")] },
      Y: { actual: [t("18:00"), t("19:00")], end: t("20:00"), planned: [t("18:00"), t("20:00")] },
    });
    expect(links(layout)).toEqual([
      { at: [t("20:00"), t("18:30")], kind: "blocked_by", link: "Y > X", warning: true },
    ]);
  }
});

test("X ended, merging after an open Y", () => {
  const layout = chartOf(
    asIssues([
      { estimate: 180, label: "Y", start: "17:00" },
      { end: "18:00", estimate: 60, label: "X", mergesAfter: ["Y"], start: "17:00" },
    ])
  );
  expect(drawing(layout)).toEqual({
    X: { actual: [t("17:00"), t("18:00")], end: t("18:00"), planned: [t("17:00"), t("18:00")] },
    Y: { actual: [t("17:00"), t("19:00")], end: t("20:00"), planned: [t("17:00"), t("20:00")] },
  });
  expect(links(layout)).toEqual([
    { at: [t("20:00"), t("18:00")], kind: "merge_after", link: "Y > X", warning: true },
  ]);
});

// R2: the overrun runs to now over the wait line it covers, and the arrow ends at the wait line's
// end; X has no actual end, so the arrow is in no warning colour.
test("X open past its planned end, merging after an open Y whose estimated end is after now", () => {
  const layout = chartOf(
    asIssues([
      { estimate: 150, label: "Y", start: "18:00" },
      { estimate: 60, label: "X", mergesAfter: ["Y"], start: "17:00" },
    ])
  );
  expect(drawing(layout)).toEqual({
    X: {
      actual: [t("17:00"), t("19:00")],
      end: t("20:30"),
      overrun: [t("18:00"), t("19:00")],
      planned: [t("17:00"), t("18:00")],
      wait: [t("18:00"), t("20:30")],
    },
    Y: { actual: [t("18:00"), t("19:00")], end: t("20:30"), planned: [t("18:00"), t("20:30")] },
  });
  expect(links(layout)).toEqual([
    { at: [t("20:30"), t("20:30")], kind: "merge_after", link: "Y > X", warning: false },
  ]);
});

test("X open past its planned end, merging after a Y that has an actual end", () => {
  const layout = chartOf(
    asIssues([
      { end: "17:30", label: "Y", start: "16:00" },
      { estimate: 60, label: "X", mergesAfter: ["Y"], start: "17:00" },
    ])
  );
  expect(drawing(layout).X).toEqual({
    actual: [t("17:00"), t("19:00")],
    end: t("19:00"),
    overrun: [t("18:00"), t("19:00")],
    planned: [t("17:00"), t("18:00")],
  });
  expect(links(layout)).toEqual([
    { at: [t("17:30"), t("19:00")], kind: "merge_after", link: "Y > X", warning: false },
  ]);
});

// R2 and Reading 8: X's start is known and it has an estimate, but the end of the row it merges
// after is not, so its end is not known: it draws no planned bar, and with it no overrun and no
// wait line, though now is past its start and its estimate.
test("X started, with an estimate, merging after an open issue row Y with no estimate", () => {
  const layout = chartOf(
    asIssues([{ label: "Y" }, { estimate: 30, label: "X", mergesAfter: ["Y"], start: "18:00" }])
  );
  expect(drawing(layout)).toEqual({
    X: { actual: [t("18:00"), t("19:00")], reason: "waits on Y" },
    Y: { reason: "no-estimate" },
  });
  expect(layout.arrows).toEqual([]);
});

test("a row that draws no planned bar draws no overrun and no wait line", () => {
  const layout = chartOf([
    { dependsOn: [], key: "y", label: "Y" },
    {
      dependsOn: [{ key: "y", kind: "merge_after" }],
      estimate: 30,
      key: "x",
      label: "X",
      start: Date.parse(clock("17:00")),
    },
    {
      dependsOn: [],
      estimate: 30,
      key: "w",
      label: "W",
      plansFrom: null,
    },
  ]);
  expect(drawing(layout)).toEqual({
    W: { reason: "start-unknown" },
    X: { actual: [t("17:00"), t("19:00")], reason: "waits on Y" },
    Y: { reason: "no-estimate" },
  });
});

// R3 and Reading 6: an arrow is drawn where a shape of each of its rows meets it.
test("an arrow is drawn only where both of its ends are drawn", () => {
  const layout = chartOf(
    asIssues([
      { estimate: 60, label: "Y" },
      { blockedBy: ["Y"], label: "X" },
      { blockedBy: ["Y"], estimate: 30, label: "W" },
      { label: "V" },
      { estimate: 30, label: "U", mergesAfter: ["V"] },
    ])
  );
  expect(drawing(layout)).toEqual({
    U: { reason: "waits on V" },
    V: { reason: "no-estimate" },
    W: { end: t("20:30"), planned: [t("20:00"), t("20:30")] },
    X: { reason: "no-estimate" },
    Y: { end: t("20:00"), planned: [t("19:00"), t("20:00")] },
  });
  expect(links(layout).map((arrow) => arrow.link)).toEqual(["Y > W"]);
});

// Reading 6: an issue whose close is known and whose start is not draws no shape, so no arrow
// leaves it, though X plans from its close.
test("an issue row with a close and no start draws no shape and no arrow", () => {
  const layout = chartOf(
    planTaskRows({
      issue: theIssue(),
      issues: new Map([
        ["CORE-9", issue("CORE-9", { closed_at: clock("18:00"), title: "The closed issue" })],
      ]),
      steps: steps(),
      tasks: [task("x", { neededIssues: ["CORE-9"], size: 30, text: "X" })],
    })
  );
  expect(drawing(layout)).toEqual({
    "The closed issue": { end: t("18:00"), reason: "no-estimate" },
    X: { end: t("19:00"), overrun: [t("18:30"), t("19:00")], planned: [t("18:00"), t("18:30")] },
  });
  expect(layout.arrows).toEqual([]);
});

// R2 and R5: a chain stays together, below each row it depends on, whatever order the rows are
// handed over in, and a row that depends on nothing plans from now.
test("a chain of three and a row that depends on nothing", () => {
  const sketch: readonly Sketch[] = [
    { blockedBy: ["B"], estimate: 30, label: "C" },
    { estimate: 15, label: "Z" },
    { estimate: 30, label: "A" },
    { blockedBy: ["A"], estimate: 30, label: "B" },
  ];
  for (const layout of bothCharts(sketch)) {
    expect(order(layout), "the chain stays together in the order of planOrder").toEqual([
      "A",
      "B",
      "C",
      "Z",
    ]);
    expect(drawing(layout)).toEqual({
      A: { end: t("19:30"), planned: [t("19:00"), t("19:30")] },
      B: { end: t("20:00"), planned: [t("19:30"), t("20:00")] },
      C: { end: t("20:30"), planned: [t("20:00"), t("20:30")] },
      Z: { end: t("19:15"), planned: [t("19:00"), t("19:15")] },
    });
  }
  // The read's places, where it gives them, order the plan's tasks.
  const placed = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: undefined,
    tasks: [
      task("c", { needs: [taskId("b")], position: 2, size: 30, text: "C" }),
      task("z", { position: 3, size: 15, text: "Z" }),
      task("a", { position: 0, size: 30, text: "A" }),
      task("b", { needs: [taskId("a")], position: 1, size: 30, text: "B" }),
    ],
  });
  expect(order(chartOf(placed))).toEqual(["A", "B", "C", "Z"]);
});

// R2 and R5: rows that depend on each other are one cycle, one line with no bar; each of its rows
// plans from its dependency outside the cycle, and what depends on the cycle plans from its rows'
// ends. Issue rows are one cycle by the walk, plan tasks by the read's cycle.
test("a cycle of two", () => {
  const sketch: readonly Sketch[] = [
    { estimate: 60, label: "D" },
    { blockedBy: ["B", "D"], estimate: 30, label: "A" },
    { blockedBy: ["A"], estimate: 45, label: "B" },
    { blockedBy: ["B"], estimate: 15, label: "C" },
  ];
  const fromTheRead = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: undefined,
    tasks: [
      task("d", { position: 0, size: 60, text: "D" }),
      task("a", { cycle: "c", needs: [taskId("b"), taskId("d")], size: 30, text: "A" }),
      task("b", { cycle: "c", needs: [taskId("a")], size: 45, text: "B" }),
      task("c", { needs: [taskId("b")], position: 1, size: 15, text: "C" }),
    ],
  });
  for (const layout of [chartOf(asIssues(sketch)), chartOf(fromTheRead)]) {
    expect(order(layout)).toEqual(["D", "cycle A B", "C"]);
    expect(drawing(layout)).toEqual({
      C: { end: t("20:00"), planned: [t("19:45"), t("20:00")] },
      D: { end: t("20:00"), planned: [t("19:00"), t("20:00")] },
    });
    expect(layout.arrows, "no arrow joins a cycle's line").toEqual([]);
  }
});

test("a member of a cycle plans from its dependency outside the cycle, and what depends on the cycle plans from its members' ends", () => {
  // A is blocked by B, inside the cycle, and by D, which ends at 20:00: A plans from 20:00 and
  // ends at 20:30. B plans from now and ends at 19:45. E waits on A and C on B.
  const layout = chartOf(
    asIssues([
      { estimate: 60, label: "D" },
      { blockedBy: ["B", "D"], estimate: 30, label: "A" },
      { blockedBy: ["A"], estimate: 45, label: "B" },
      { blockedBy: ["B"], estimate: 15, label: "C" },
      { blockedBy: ["A"], estimate: 15, label: "E" },
    ])
  );
  expect(drawing(layout).C?.planned).toEqual([t("19:45"), t("20:00")]);
  expect(drawing(layout).E?.planned).toEqual([t("20:30"), t("20:45")]);
});

// R5: a row with no place stands just before the first row with a place that depends on it.
test("an issue row with no place that a task with a place needs", () => {
  const layout = chartOf(
    planTaskRows({
      issue: theIssue(),
      issues: new Map([["CORE-9", issue("CORE-9", { title: "The needed issue" })]]),
      steps: undefined,
      tasks: [
        task("t1", { position: 0, size: 30, text: "T1" }),
        task("t2", { neededIssues: ["CORE-9"], position: 1, size: 30, text: "T2" }),
        task("t3", { position: 2, size: 30, text: "T3" }),
      ],
    })
  );
  expect(order(layout)).toEqual(["T1", "The needed issue", "T2", "T3"]);
});

// R2 and R5: the walk stands X below the Y it is blocked by, and X's times are the same in either
// order of the rows.
test("X handed over before the Y it is blocked by, with no place on either", () => {
  const x: Sketch = { blockedBy: ["Y"], estimate: 30, label: "X" };
  const y: Sketch = { estimate: 60, label: "Y" };
  const before = chartOf(asIssues([x, y]));
  const after = chartOf(asIssues([y, x]));
  expect(order(before)).toEqual(["Y", "X"]);
  expect(order(after)).toEqual(["Y", "X"]);
  expect(drawing(before).X).toEqual({ end: t("20:30"), planned: [t("20:00"), t("20:30")] });
  expect(drawing(before)).toEqual(drawing(after));
  // Handed to the layout itself out of the walk's order, X still plans from Y's end.
  const rows = asIssues([x, y]);
  const handed = planChart(
    rows.map((row) => ({ kind: "row" as const, row })),
    { due: undefined, now: NOW, ticks: 12, timeZone: ZONE }
  );
  expect(drawing(handed).X).toEqual({ end: t("20:30"), planned: [t("20:00"), t("20:30")] });
});

/** Each tick as its instant and whether it starts a day. */
function ticksOf(layout: GanttLayout): string[] {
  return layout.axis.ticks.map((tick) => `${iso(tick.at)}${tick.day ? " day" : ""}`);
}

/** The hour and minute `at` reads as in Los Angeles. */
function laWallTime(at: number): string {
  return new Intl.DateTimeFormat("en-US", {
    hour: "2-digit",
    hourCycle: "h23",
    minute: "2-digit",
    timeZone: ZONE,
  }).format(at);
}

// R4: the axis holds the shapes, now and the end of the due day; the step is the smallest that
// puts no more ticks on it than are allowed; a tick of hours stands at a whole step from local
// midnight and a tick of days at local midnight.
test("a span of 30 hours and a span of 10 days in America/Los_Angeles, with a due date", () => {
  // 2026-11-25T02:00Z is 18:00 on 24 November in Los Angeles; 25 November ends at 08:00Z on the
  // 26th, 30 hours later.
  const hours = chartOf(asIssues([{ estimate: 60, label: "A" }]), {
    due: "2026-11-25",
    now: Date.parse("2026-11-25T02:00:00Z"),
  });
  expect(hours.axis.from).toBe(Date.parse("2026-11-25T02:00:00Z"));
  expect(hours.axis.to, "the axis reaches the end of the due day").toBe(
    Date.parse("2026-11-26T08:00:00Z")
  );
  expect(hours.axis.step).toBe(3 * HOUR);
  expect(ticksOf(hours)).toEqual([
    "2026-11-25T02:00:00.000Z",
    "2026-11-25T05:00:00.000Z",
    "2026-11-25T08:00:00.000Z day",
    "2026-11-25T11:00:00.000Z",
    "2026-11-25T14:00:00.000Z",
    "2026-11-25T17:00:00.000Z",
    "2026-11-25T20:00:00.000Z",
    "2026-11-25T23:00:00.000Z",
    "2026-11-26T02:00:00.000Z",
    "2026-11-26T05:00:00.000Z",
    "2026-11-26T08:00:00.000Z day",
  ]);
  for (const tick of hours.axis.ticks) {
    expect(Number(laWallTime(tick.at).slice(0, 2)) % 3, "a whole step from local midnight").toBe(0);
    expect(laWallTime(tick.at) === "00:00", "a tick at local midnight starts a day").toBe(tick.day);
  }
  const days = chartOf(asIssues([{ estimate: 60, label: "A" }]), {
    due: "2026-11-25",
    now: Date.parse("2026-11-16T08:00:00Z"),
  });
  expect(days.axis.step).toBe(DAY);
  expect(days.axis.to).toBe(Date.parse("2026-11-26T08:00:00Z"));
  expect(ticksOf(days)).toEqual(
    Array.from(
      { length: 11 },
      (_unused, index) => `2026-11-${String(16 + index).padStart(2, "0")}T08:00:00.000Z day`
    )
  );
  expect(days.axis.ticks.every((tick) => laWallTime(tick.at) === "00:00")).toBe(true);
});

test("the span of 30 hours with 4 ticks allowed", () => {
  const layout = chartOf(asIssues([{ estimate: 60, label: "A" }]), {
    due: "2026-11-25",
    now: Date.parse("2026-11-25T02:00:00Z"),
    ticks: 4,
  });
  expect(layout.axis.step).toBe(12 * HOUR);
  expect(ticksOf(layout)).toEqual([
    "2026-11-25T08:00:00.000Z day",
    "2026-11-25T20:00:00.000Z",
    "2026-11-26T08:00:00.000Z day",
  ]);
  expect(layout.axis.ticks.length).toBeLessThanOrEqual(4);
});

test("a span of ten days with 12 ticks allowed draws no more than 12", () => {
  // Ten days and 23 hours: 11 midnights, 22 ticks of 12 hours.
  const layout = chartOf(asIssues([{ estimate: 60, label: "A" }]), {
    due: "2026-11-25",
    now: Date.parse("2026-11-15T09:00:00Z"),
  });
  expect(layout.axis.step).toBe(DAY);
  expect(layout.axis.ticks.length).toBe(11);
  expect(layout.axis.ticks.length).toBeLessThanOrEqual(12);
});

// The chart allows one tick for each 48 px of its axis column, and never more than 12 (R4): no
// tick on a column too narrow for one label, four on the column a 1024 px window draws beside the
// Contents pane, and 12 from 576 px up.
test("`axisTicksFor` allows 0 ticks at 47 px, 4 at 228 px, 12 at 624 px and 12 at 700 px", () => {
  expect([47, 228, 624, 700].map(axisTicksFor)).toEqual([0, 4, 12, 12]);
});

test("a span of two years has ticks 28 days apart", () => {
  const layout = chartOf(
    asIssues([{ end: "18:00", label: "A" }]).map((row) => ({
      ...row,
      start: Date.parse("2025-01-01T12:00:00Z"),
    }))
  );
  expect(layout.axis.step).toBe(28 * DAY);
  const ticks = layout.axis.ticks;
  expect(ticks.length).toBeGreaterThan(12);
  expect(iso(ticks[0]?.at ?? 0), "the first midnight on the axis").toBe("2025-01-02T08:00:00.000Z");
  for (const [index, tick] of ticks.entries()) {
    expect(tick.day).toBe(true);
    expect(laWallTime(tick.at)).toBe("00:00");
    const before = ticks[index - 1];
    if (before !== undefined) {
      expect(Math.round((tick.at - before.at) / DAY), "28 days after the tick before").toBe(28);
    }
  }
});

test("a span over 2026-11-01 in America/Los_Angeles stands its ticks at local wall times", () => {
  // From 22:00 on 31 October (PDT, 05:00Z) to 09:00 on 1 November (PST, 17:00Z): the clock goes
  // back from 02:00 to 01:00 at 09:00Z, so the ticks of 3 hours stand at 00:00 (07:00Z), 03:00
  // (11:00Z, four hours on), 06:00 and 09:00 local time.
  const layout = chartOf(asIssues([{ estimate: 720, label: "A" }]), {
    now: Date.parse("2026-11-01T05:00:00Z"),
  });
  expect(layout.axis.step).toBe(3 * HOUR);
  expect(ticksOf(layout)).toEqual([
    "2026-11-01T07:00:00.000Z day",
    "2026-11-01T11:00:00.000Z",
    "2026-11-01T14:00:00.000Z",
    "2026-11-01T17:00:00.000Z",
  ]);
  expect(layout.axis.ticks.map((tick) => laWallTime(tick.at))).toEqual([
    "00:00",
    "03:00",
    "06:00",
    "09:00",
  ]);
});

test("due 2026-11-25 in America/Los_Angeles ends at 2026-11-26T08:00:00Z", () => {
  const layout = chartOf(asIssues([{ estimate: 60, label: "A" }]), { due: "2026-11-25" });
  expect(layout.due).toBe(Date.parse("2026-11-26T08:00:00Z"));
  expect(layout.now).toBe(NOW);
  expect(chartOf(asIssues([{ estimate: 60, label: "A" }])).due, "no due date").toBeUndefined();
});

test("a span shorter than one hour is drawn one hour long", () => {
  const layout = chartOf(asIssues([{ estimate: 20, label: "A" }]));
  expect([iso(layout.axis.from), iso(layout.axis.to)]).toEqual([t("19:00"), t("20:00")]);
  expect(layout.axis.step).toBe(HOUR);
  expect(ticksOf(layout)).toEqual([t("19:00"), t("20:00")]);
});

// R6 and Reading 3: a Legion task's actual start is the start of its earliest record. The first
// test of INFRA-5519's captured read: `dispatch api --path /api/v1/issues/INFRA-5519/steps`, read
// on 2026-11-30.
test("one task with two records, the second still running", () => {
  const chart = capturedTask(capturedSteps("INFRA-5519"), "chart");
  expect(chart.steps?.map((one) => one.ended_at === null)).toEqual([false, true]);
  const rows = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: steps(chart),
    tasks: [task("chart", { size: 600, text: "Chart" })],
  });
  expect(rows).toEqual([
    {
      dependsOn: [],
      estimate: 600,
      key: taskId("chart"),
      label: "Chart",
      start: Date.parse("2026-11-30T10:55:55.67991Z"),
    },
  ]);
  expect(drawing(chartOf(rows, { now: CAPTURED_NOW })).Chart?.actual).toEqual([
    "2026-11-30T10:55:55.679Z",
    "2026-11-30T14:00:00.000Z",
  ]);
});

// R6: a task that has run each of its steps and has no merge record waits or is held, and is open.
// The first test of INFRA-3863's captured read: `dispatch api --path
// /api/v1/issues/INFRA-3863/steps`, read on 2026-11-30.
test("one with each record ended and no merge record", () => {
  const captured = capturedTask(capturedSteps("INFRA-3863"), "a");
  const ran = captured.steps?.filter((one) => one.kind !== "merge") ?? [];
  expect(ran.map((one) => [one.kind, one.ended_at === null])).toEqual([
    ["step", false],
    ["retro", false],
  ]);
  const [row] = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: steps({ ...captured, steps: ran }),
    tasks: [task("a", { text: "A" })],
  });
  expect(row?.start).toBe(Date.parse("2026-11-30T08:28:32.751759Z"));
  expect(row?.end, "no actual end").toBeUndefined();
  expect(drawing(chartOf(row === undefined ? [] : [row], { now: CAPTURED_NOW })).A?.actual).toEqual(
    ["2026-11-30T08:28:32.751Z", "2026-11-30T14:00:00.000Z"]
  );
});

test("one whose last record is of kind merge", () => {
  const captured = capturedSteps("INFRA-3863");
  expect(capturedTask(captured, "a").steps?.at(-1)?.kind).toBe("merge");
  const [row] = planTaskRows({
    issue: theIssue(INFRA_3863_CLOSED),
    issues: new Map(),
    steps: captured,
    tasks: [task("a", { text: "A" })],
  });
  // The merge record's end, before the issue's close.
  expect([row?.start, row?.end]).toEqual([
    Date.parse("2026-11-30T08:28:32.751759Z"),
    Date.parse("2026-11-30T10:35:09.068040274Z"),
  ]);
});

test("an issue that has closed", () => {
  const captured = capturedTask(capturedSteps("INFRA-3863"), "a");
  const [row] = planTaskRows({
    issue: theIssue(INFRA_3863_CLOSED),
    issues: new Map(),
    steps: steps({
      ...captured,
      steps: captured.steps?.filter((one) => one.kind !== "merge") ?? [],
    }),
    tasks: [task("a", { text: "A" })],
  });
  expect(row?.end).toBe(Date.parse(INFRA_3863_CLOSED));
});

// The first test of INFRA-6646's captured read: `dispatch api --path
// /api/v1/issues/INFRA-6646/steps`, read on 2026-11-30.
test("one with no record", () => {
  const captured = capturedSteps("INFRA-6646");
  expect(captured.tasks).toEqual([]);
  const layout = chartOf(
    planTaskRows({
      issue: theIssue(),
      issues: new Map(),
      steps: captured,
      tasks: [task("t1", { size: 30, text: "T1" })],
    })
  );
  expect(drawing(layout)).toEqual({ T1: { end: t("19:30"), planned: [t("19:00"), t("19:30")] } });
  const empty = chartOf(
    planTaskRows({
      issue: theIssue(),
      issues: new Map(),
      steps: steps({ steps: [], task: "t1" }),
      tasks: [task("t1", { size: 30, text: "T1" })],
    })
  );
  expect(drawing(empty).T1?.actual, "a Legion task with no record").toBeUndefined();
});

/** The root's check k5 fixture (dispatch://INFRA-2395/artifact/plan-chart-fixture-json version
 *  2): INFRA-4063's 13 plan tasks and its steps read, and INFRA-1253's 65 plan tasks with their
 *  sizes in days, read at `read_at`. */
interface ChartFixture {
  readonly "INFRA-1253": {
    readonly plan_tasks: readonly {
      readonly id: string;
      readonly needs: readonly string[];
      readonly size_days: number;
    }[];
  };
  readonly "INFRA-4063": {
    readonly plan_tasks: readonly { readonly id: string; readonly needs: readonly string[] }[];
    readonly steps: IssueSteps;
  };
  readonly read_at: string;
}

function chartFixture(): ChartFixture {
  return JSON.parse(readFileSync(join(import.meta.dir, "plan-chart-fixture.json"), "utf8"));
}

test("the task default", () => {
  const fixture = chartFixture();
  const rows = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: fixture["INFRA-4063"].steps,
    tasks: [],
  });
  expect(rows).toEqual([
    {
      dependsOn: [],
      key: "default",
      label: PLAN_WORDS.legion_run,
      start: Date.parse("2026-11-18T02:10:08.821398Z"),
    },
  ]);
  expect(PLAN_WORDS.legion_run).toBe("Legion's run");
});

// The first test of INFRA-4116's captured read: `dispatch api --path
// /api/v1/issues/INFRA-4116/steps`, read on 2026-11-30.
test("a task id that names no plan task", () => {
  const captured = capturedSteps("INFRA-4116");
  const rows = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: captured,
    tasks: [task("t1", { size: 30, text: "T1" })],
  });
  expect(rows.map((row) => [row.key, row.label, row.estimate, row.start, row.end])).toEqual([
    [taskId("t1"), "T1", 30, undefined, undefined],
    [
      "t-several-merges",
      "t-several-merges",
      undefined,
      Date.parse("2026-11-28T17:26:17.43416Z"),
      undefined,
    ],
  ]);
});

// R6 at version 22: its architect replaced `default` with an owner's plan, whose task started
// after `default` stopped, so `default` ends where it stopped.
test("the task default whose newest record ended with the result stopped, and a task that started after that end", () => {
  const captured = capturedSteps("INFRA-5519");
  const rows = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: captured,
    tasks: [task("chart", { size: 600, text: "Chart" })],
  });
  expect(rows.map((row) => [row.key, row.label, row.start, row.end])).toEqual([
    [taskId("chart"), "Chart", Date.parse("2026-11-30T10:55:55.67991Z"), undefined],
    [
      "default",
      "Legion's run",
      Date.parse("2026-11-30T08:28:32.993262Z"),
      Date.parse("2026-11-30T10:17:32.13038893Z"),
    ],
  ]);
  expect(drawing(chartOf(rows, { now: CAPTURED_NOW }))["Legion's run"]?.actual).toEqual([
    "2026-11-30T08:28:32.993Z",
    "2026-11-30T10:17:32.130Z",
  ]);
});

test("a stopped last record with no task started after it: the task is open", () => {
  const stopped = capturedTask(capturedSteps("INFRA-5519"), "default");
  expect(stopped.steps?.at(-1)?.result).toBe("stopped");
  const rows = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: steps(stopped),
    tasks: [],
  });
  expect(rows.map((row) => [row.key, row.end])).toEqual([["default", undefined]]);
  // A task that started before the stop replaces nothing.
  const earlier = { steps: [record("t9", "step", "2026-11-30T09:00:00Z", null, "")], task: "t9" };
  const both = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: steps(stopped, earlier),
    tasks: [],
  });
  expect(both.map((row) => [row.key, row.end])).toEqual([
    ["default", undefined],
    ["t9", undefined],
  ]);
});

// Departure 8: a failed merge, or a record after a merge, means the work goes on. No failed merge
// record was found among the issues read on 2026-11-30, so the case is built from INFRA-3863's
// passed merge record with its result set to failed.
test("a failed merge record, then a step: the task is open (INFRA-3863's merge record with its result set to failed)", () => {
  const captured = capturedTask(capturedSteps("INFRA-3863"), "a");
  const [step, retro, merge] = captured.steps ?? [];
  if (step === undefined || retro === undefined || merge === undefined) {
    throw new Error("INFRA-3863's read holds a step, a retro and a merge record");
  }
  const failed: StepRecord = { ...merge, result: "failed" };
  const again: StepRecord = {
    ...step,
    ended_at: null,
    result: "",
    started_at: "2026-11-30T10:40:00Z",
  };
  const endOf = (records: readonly StepRecord[]) =>
    planTaskRows({
      issue: theIssue(),
      issues: new Map(),
      steps: steps({ ...captured, steps: [...records] }),
      tasks: [task("a", { text: "A" })],
    })[0]?.end;
  expect(endOf([step, retro, failed]), "a failed merge record last").toBeUndefined();
  expect(endOf([step, retro, failed, again]), "a failed merge record, then a step").toBeUndefined();
  expect(endOf([step, retro, merge, again]), "a passed merge record, then a step").toBeUndefined();
  expect(
    endOf([step, retro, { ...merge, ended_at: null, result: "" }]),
    "a running merge"
  ).toBeUndefined();
  expect(endOf([step, retro, merge]), "a passed merge record last").toBe(
    Date.parse("2026-11-30T10:35:09.068040274Z")
  );
});

test("a first record with no start: the actual start is the earliest start", () => {
  const captured = capturedTask(capturedSteps("INFRA-4116"), "t-several-merges");
  const [first, ...rest] = captured.steps ?? [];
  if (first === undefined) throw new Error("INFRA-4116's read holds a record");
  const [row] = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: steps({ ...captured, steps: [{ ...first, started_at: null }, ...rest] }),
    tasks: [],
  });
  expect(row?.start).toBe(Date.parse("2026-11-28T19:34:50.196923Z"));
});

// Reading 2: a Legion task gives its times to the task of its block id in the plan document
// alone.
test("a block of the spec with a Legion task's id matches nothing", () => {
  const rows = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: steps({ steps: [record("t9", "step", clock("17:00"), null, "")], task: "t9" }),
    tasks: [
      { ...task("t9", { text: "The spec's t9" }), id: blockNodeId("spec", "t9") },
      task("t1", { text: "T1" }),
    ],
  });
  expect(rows.map((row) => [row.key, row.start])).toEqual([
    [blockNodeId("spec", "t9"), undefined],
    [taskId("t1"), undefined],
    ["t9", Date.parse(clock("17:00"))],
  ]);
});

// R6 and Reading 4: the plan's tasks that Legion does not run on their own plan from the actual
// start of Legion's run.
test("the plan's tasks with no Legion task of their own plan from Legion's run's start", () => {
  const layout = chartOf(
    planTaskRows({
      issue: theIssue(),
      issues: new Map(),
      steps: steps({
        steps: [record("default", "step", clock("17:00"), null, "")],
        task: "default",
      }),
      tasks: [
        task("t1", { size: 30, text: "T1" }),
        task("t2", { needs: [taskId("t1")], size: 30, text: "T2" }),
      ],
    })
  );
  expect(drawing(layout)).toEqual({
    "Legion's run": { actual: [t("17:00"), t("19:00")], reason: "no-estimate" },
    T1: { end: t("19:00"), overrun: [t("17:30"), t("19:00")], planned: [t("17:00"), t("17:30")] },
    T2: { end: t("19:30"), planned: [t("19:00"), t("19:30")] },
  });
});

// Reading 4: the tasks Legion's run carries end when it ends; an ended task is not open, so its
// end is not held to now and it draws no overrun.
test("the tasks Legion's run carries are ended when it ends by a passed merge record", () => {
  const rows = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: steps({
      steps: [
        record("default", "step", clock("17:00"), clock("17:40"), "passed"),
        record("default", "merge", clock("17:40"), clock("17:50"), "passed"),
      ],
      task: "default",
    }),
    tasks: [
      task("t1", { size: 30, text: "T1" }),
      task("t2", { needs: [taskId("t1")], size: 30, text: "T2" }),
    ],
  });
  expect(rows.map((row) => [row.label, row.plansFrom, row.ended])).toEqual([
    ["T1", Date.parse(clock("17:00")), true],
    ["T2", Date.parse(clock("17:00")), true],
    ["Legion's run", undefined, undefined],
  ]);
  expect(drawing(chartOf(rows))).toEqual({
    "Legion's run": { actual: [t("17:00"), t("17:50")], end: t("17:50"), reason: "no-estimate" },
    T1: { end: t("17:30"), planned: [t("17:00"), t("17:30")] },
    T2: { end: t("18:00"), planned: [t("17:30"), t("18:00")] },
  });
});

test("the tasks Legion's run carries are ended when the issue closes", () => {
  const layout = chartOf(
    planTaskRows({
      issue: theIssue(clock("18:30")),
      issues: new Map(),
      steps: steps({
        steps: [record("default", "step", clock("17:00"), null, "")],
        task: "default",
      }),
      tasks: [task("t1", { size: 30, text: "T1" })],
    })
  );
  expect(drawing(layout)).toEqual({
    "Legion's run": { actual: [t("17:00"), t("18:30")], end: t("18:30"), reason: "no-estimate" },
    T1: { end: t("17:30"), planned: [t("17:00"), t("17:30")] },
  });
});

// Reading 5: the issue's close ends every own task.
test("an own task of a closed issue with no Legion task is ended at the close", () => {
  const rows = planTaskRows({
    issue: theIssue(clock("18:00")),
    issues: new Map(),
    steps: steps({ steps: [record("t1", "step", clock("17:00"), null, "")], task: "t1" }),
    tasks: [
      task("t1", { size: 30, text: "T1" }),
      task("t2", { needs: [taskId("t1")], size: 30, text: "T2" }),
    ],
  });
  expect(rows.map((row) => [row.label, row.end, row.ended])).toEqual([
    ["T1", Date.parse(clock("18:00")), undefined],
    ["T2", undefined, true],
  ]);
  expect(drawing(chartOf(rows))).toEqual({
    T1: { actual: [t("17:00"), t("18:00")], end: t("18:00"), planned: [t("17:00"), t("17:30")] },
    T2: { end: t("18:30"), planned: [t("18:00"), t("18:30")] },
  });
});

// R6: a task of an issue under the issue takes no actual times and its start is not known, so it
// draws no planned bar and its row names its issue; the task that needs it names it. A Legion
// task of this issue's own read with the same block id is a row of its own.
test("a task of the issue under the issue, with a size, and a task of the issue that needs it", () => {
  const child = "CORE-2/plan-md#x1";
  const rows = planTaskRows({
    issue: theIssue(),
    issues: new Map(),
    steps: steps({ steps: [record("x1", "step", clock("17:00"), null, "")], task: "x1" }),
    tasks: [
      task("own", { needs: [child], position: 0, size: 30, text: "Own" }),
      { ...task("x1", { size: 45, text: "The child's x1" }), id: child, issue: "CORE-2" },
    ],
  });
  expect(rows.find((row) => row.key === child)).toEqual({
    dependsOn: [],
    estimate: 45,
    key: child,
    label: "The child's x1",
    plansFrom: null,
  });
  const layout = chartOf(rows);
  expect(drawing(layout)).toEqual({
    Own: { reason: "waits on The child's x1" },
    "The child's x1": { reason: "start-unknown" },
    x1: { actual: [t("17:00"), t("19:00")], reason: "no-estimate" },
  });
  expect(layout.arrows).toEqual([]);
});

// Root check k5: INFRA-4063's plan tasks, handed over in their written order with no place, and
// its steps read, at the read's clock.
test("plan-chart-fixture.json's INFRA-4063: thirteen tasks with no estimate and Legion's run to the read", () => {
  const fixture = chartFixture();
  const readAt = Date.parse(fixture.read_at);
  const { plan_tasks: written, steps: read } = fixture["INFRA-4063"];
  const layout = chartOf(
    planTaskRows({
      issue: theIssue(),
      issues: new Map(),
      steps: read,
      tasks: written.map((one) =>
        task(one.id, {
          text: one.id,
          ...(one.needs.length === 0 ? {} : { needs: one.needs.map(taskId) }),
        })
      ),
    }),
    { now: readAt }
  );
  expect(layout.rows.every((line) => line.kind === "row")).toBe(true);
  expect(layout.rows.map((line) => (line.kind === "row" ? line.row.key : "cycle")).sort()).toEqual(
    [...written.map((one) => taskId(one.id)), "default"].sort()
  );
  const drawn = drawing(layout);
  expect(drawn["Legion's run"]).toEqual({
    actual: ["2026-11-18T02:10:08.821Z", "2026-11-23T23:49:33.000Z"],
    reason: "no-estimate",
  });
  for (const one of written) {
    const row = drawn[one.id];
    expect(row?.planned, `${one.id} draws no planned bar`).toBeUndefined();
    if (one.needs.length === 0) expect(row?.reason).toBe("no-estimate");
    else expect(one.needs.map((id) => `waits on ${id}`)).toContain(row?.reason ?? "");
  }
  expect(written.filter((one) => one.needs.length === 0).map((one) => one.id)).toEqual(["t1"]);
});

// Root check k5: INFRA-1253's 65 tasks, each day of size taken as 39 minutes and rounded to the
// nearest whole minute, handed over in their written order with no place and with no steps read:
// each plans from the read's clock, after every task it needs.
test("plan-chart-fixture.json's INFRA-1253: 65 tasks whose latest planned end is 1,453 minutes after the read", () => {
  const fixture = chartFixture();
  const readAt = Date.parse(fixture.read_at);
  const written = fixture["INFRA-1253"].plan_tasks;
  const layout = chartOf(
    planTaskRows({
      issue: theIssue(),
      issues: new Map(),
      steps: undefined,
      tasks: written.map((one) =>
        task(one.id, {
          size: Math.round(one.size_days * 39),
          text: one.id,
          ...(one.needs.length === 0 ? {} : { needs: one.needs.map(taskId) }),
        })
      ),
    }),
    { now: readAt }
  );
  const bars = new Map(
    layout.rows.flatMap((line) => (line.kind === "row" ? [[line.row.key, line] as const] : []))
  );
  expect(bars.size).toBe(65);
  expect(layout.rows.length).toBe(65);
  for (const one of written) {
    const planned = bars.get(taskId(one.id))?.planned;
    expect(planned, `${one.id} draws a planned bar`).toBeDefined();
    for (const needed of one.needs) {
      expect(planned?.from ?? 0, `${one.id} starts after ${needed} ends`).toBeGreaterThanOrEqual(
        bars.get(taskId(needed))?.planned?.to ?? Number.POSITIVE_INFINITY
      );
    }
  }
  const latest = Math.max(...[...bars.values()].map((line) => line.planned?.to ?? 0));
  expect((latest - readAt) / MINUTE).toBe(1453);
});
