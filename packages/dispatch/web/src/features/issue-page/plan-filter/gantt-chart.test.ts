import { expect, setSystemTime, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { StepTask } from "@legion/contracts";

import type {
  ArtifactBlock,
  BlockAttributeValue,
  IssueDetails,
  IssueSteps,
  StepRecord,
} from "../../../api/types";
import { stepRecord } from "../../steps/step-record-fixture";
import { artifact, issueDetails, node } from "../decisions-filter/decisions-fixtures";
import type { NodeChip, TreeNode } from "../issue-tree";
import { BLOCK_ATTRIBUTE_LABELS, PLAN_WORDS } from "../page-words";
import { blockNodeId } from "../statement-rules";
import {
  estimateMinutes,
  estimateWords,
  type GanttIssue,
  issueRows,
  planTaskRows,
} from "./gantt-rows";
import type { GanttAxis } from "./gantt-time";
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
 * The Gantt chart's rows and layout (check v-gantt): rows made by the two
 * adapters (`planTaskRows`, `issueRows`) and laid out by `planOrder` and `planChart`, with a fixed
 * clock and the reader's zone America/Los_Angeles, and 12 ticks allowed unless a case says
 * otherwise.
 *
 * A case written once for both adapters (`Sketch`) is drawn from issue rows, whose start and
 * estimate the caller gives by key and whose end is the issue's close, and from plan tasks, whose
 * start and end come from Legion's step records: a running record for a start with no end, and a
 * passed merge record for an end. Both must draw the same shapes for the same times.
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

/** One step record of Legion's task `task`, as the steps read answers it, with the fixture's
 *  fields where the chart reads none (`stepRecord`). */
function record(
  task: string,
  kind: StepRecord["kind"],
  startedAt: string | null,
  endedAt: string | null,
  result: StepRecord["result"]
): StepRecord {
  return stepRecord({
    ended_at: endedAt,
    id: `${task} ${kind} ${startedAt ?? ""} ${endedAt ?? ""}`,
    kind,
    result,
    role: kind === "merge" ? "merger" : "implementer",
    started_at: startedAt,
    step: kind === "step" ? 1 : 0,
    task,
    type: kind === "step" ? "implementation" : "",
  });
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

/** One issue as an issue listing row gives it to `issueRows`: open and blocked by nothing, unless
 *  `extra` says otherwise. */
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

/** A reason by the label of the row waited on, else by its kind. */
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
    };
  }
  return drawn;
}

/** Each arrow the chart draws, by the labels of its two rows. */
function links(layout: GanttLayout) {
  const labels = labelsOf(layout);
  return layout.arrows.map((arrow) => ({
    at: [iso(arrow.fromAt), iso(arrow.toAt)],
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
 *  actual start and end as `hhmm` on 2026-11-24 UTC, and the labels of the rows it is blocked by. */
interface Sketch {
  readonly blockedBy?: readonly string[];
  readonly end?: string;
  readonly estimate?: number;
  readonly label: string;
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
    blocks: blocks(
      Object.fromEntries(
        sketches.flatMap((one) =>
          one.estimate === undefined ? [] : [[blockOf(one.label), one.estimate]]
        )
      )
    ),
    issue: theIssue(),
    steps: steps(
      ...sketches.flatMap((one): StepTask[] => {
        const id = blockOf(one.label);
        const start = one.start === undefined ? null : clock(one.start);
        if (one.end !== undefined) {
          return [
            {
              document: null,
              needs: null,
              steps: [record(id, "merge", start, clock(one.end), "passed")],
              task: id,
            },
          ];
        }
        return start === null
          ? []
          : [
              {
                document: null,
                needs: null,
                steps: [record(id, "step", start, null, "")],
                task: id,
              },
            ];
      })
    ),
    tasks: sketches.map((one) =>
      task(blockOf(one.label), {
        chips: needs(...(one.blockedBy ?? []).map(blockOf)),
        text: one.label,
      })
    ),
  });
}

/** The chart of a case written once, drawn from each adapter's rows. */
function bothCharts(sketches: readonly Sketch[]): readonly GanttLayout[] {
  return [chartOf(asIssues(sketches)), chartOf(asTasks(sketches))];
}

// R1: each adapter's rows carry the key, the label, the estimate, the actual times and the
// dependencies: an issue's `blocked_by` keys, and the tasks a plan task needs.
test("rows of both adapters carry their key, label, estimate, times and dependencies", () => {
  expect(
    issueRows(
      [
        issue("CORE-5", {
          blocked_by: ["CORE-3"],
          closed_at: clock("18:00"),
          title: "Ship the chart",
        }),
      ],
      new Map([["CORE-5", { estimate: 90, start: Date.parse(clock("17:00")) }]])
    )
  ).toEqual([
    {
      dependsOn: ["CORE-3"],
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
      blocks: blocks({ t2: 45 }),
      steps: steps({
        document: null,
        needs: null,
        steps: [record("t2", "step", clock("17:00"), null, "")],
        task: "t2",
      }),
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
    {
      dependsOn: [taskId("t1")],
      estimate: 45,
      key: taskId("t2"),
      label: "Draw the bars.",
      start: Date.parse(clock("17:00")),
    },
  ]);
});

// The blocks read gives a `minutes` item as a JSON number. A string, as an older server gave the
// size, is no estimate.
test("plan task blocks whose size item, of kind minutes, reads 45, 120, 90, the string 45m and the string 90, and one with no size", () => {
  const rows = planTaskRows({
    blocks: blocks({ a: 45, b: 120, c: 90, d: "45m", e: "90" }),
    issue: theIssue(),
    steps: undefined,
    tasks: ["a", "b", "c", "d", "e", "f"].map((id) => task(id)),
  });
  expect(rows.map((row) => row.estimate)).toEqual([45, 120, 90, undefined, undefined, undefined]);
  expect(
    rows.flatMap((row) => (row.estimate === undefined ? [] : [estimateWords(row.estimate)]))
  ).toEqual(["45m", "2h", "1h30m"]);
  const layout = chartOf(rows);
  expect(
    layout.rows.map((line) =>
      line.kind === "row" && line.planned !== undefined
        ? (line.planned.to - line.planned.from) / MINUTE
        : undefined
    )
  ).toEqual([45, 120, 90, undefined, undefined, undefined]);
  for (const label of ["Task d.", "Task e.", "Task f."]) {
    expect(drawing(layout)[label]?.reason, label).toBe("no-estimate");
  }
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
    steps: undefined,
    tasks: ["t1", "t2", "t3", "t4"].map((id) => task(id)),
  });
  expect(rows.map((row) => row.estimate)).toEqual([45, 120, 90, undefined]);
});

// The server stores sizes of 0 and above 10,000 minutes, up to the largest safe integer, which the
// chart draws as no estimate.
test("plan task blocks whose size item reads 0, 10001 and 9007199254740991", () => {
  const rows = planTaskRows({
    blocks: blocks({ a: 0, b: 10_001, c: Number.MAX_SAFE_INTEGER }),
    issue: theIssue(),
    steps: undefined,
    tasks: ["a", "b", "c"].map((id) => task(id)),
  });
  expect(rows.map((row) => row.estimate)).toEqual([undefined, undefined, undefined]);
  const drawn = drawing(chartOf(rows));
  for (const label of ["Task a.", "Task b.", "Task c."]) {
    expect(drawn[label]?.planned, label).toBeUndefined();
    expect(drawn[label]?.reason, label).toBe("no-estimate");
  }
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

// R1: an adapter is a function of its input alone, so the clock, moved a minute between the two
// calls, changes nothing it answers.
test("each adapter given the same input twice answers equal rows", () => {
  const sketch: readonly Sketch[] = [
    { estimate: 60, label: "Y", start: "17:00" },
    { blockedBy: ["Y"], estimate: 30, label: "X" },
  ];
  try {
    setSystemTime(new Date(NOW));
    const issues = asIssues(sketch);
    const tasks = asTasks(sketch);
    setSystemTime(new Date(NOW + MINUTE));
    expect(asIssues(sketch)).toEqual(issues);
    expect(asTasks(sketch)).toEqual(tasks);
  } finally {
    setSystemTime();
  }
});

test("issue rows that carry `blocked_by`", () => {
  const layout = chartOf(
    issueRows(
      [
        issue("CORE-1", { title: "Y" }),
        issue("CORE-2", { blocked_by: undefined, needs: ["CORE-1"], title: "X" }),
        issue("CORE-3", { blocked_by: ["CORE-1"], title: "W" }),
      ],
      new Map([
        ["CORE-1", { estimate: 60 }],
        ["CORE-2", { estimate: 30 }],
        ["CORE-3", { estimate: 30 }],
      ])
    )
  );
  expect(links(layout)).toEqual([
    { at: [t("20:00"), t("20:00")], link: "Y > X", warning: false },
    { at: [t("20:00"), t("20:00")], link: "Y > W", warning: false },
  ]);
});

test("a `merge_after` member of an issue row draws no arrow", () => {
  const merging = { ...issue("CORE-2", { title: "X" }), merge_after: ["CORE-1"] };
  const rows = issueRows(
    [issue("CORE-1", { title: "Y" }), merging],
    new Map([
      ["CORE-1", { estimate: 60 }],
      ["CORE-2", { estimate: 30 }],
    ])
  );
  expect(rows.find((row) => row.key === "CORE-2")?.dependsOn).toEqual([]);
  expect(chartOf(rows).arrows).toEqual([]);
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
  const layout = chartOf([{ dependsOn: ["nobody"], estimate: 30, key: "x", label: "X" }]);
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
      { at: [t("19:30"), t("19:30")], link: "Y > X", warning: false },
    ]);
  }
});

// R3: X started while Y was still to end: the arrow runs back to X's actual start, in the warning
// colour.
test("X started before Y ended", () => {
  for (const layout of bothCharts([
    { end: "18:30", estimate: 60, label: "Y", start: "17:00" },
    { blockedBy: ["Y"], estimate: 60, label: "X", start: "18:00" },
  ])) {
    expect(drawing(layout)).toEqual({
      X: { actual: [t("18:00"), t("19:00")], end: t("19:00"), planned: [t("18:00"), t("19:00")] },
      Y: { actual: [t("17:00"), t("18:30")], end: t("18:30"), planned: [t("17:00"), t("18:00")] },
    });
    expect(links(layout)).toEqual([{ at: [t("18:30"), t("18:00")], link: "Y > X", warning: true }]);
  }
});

// R3: X started once Y had ended: the arrow runs from Y's end to X's actual start, in the plain
// colour.
test("X started after Y ended", () => {
  for (const layout of bothCharts([
    { end: "18:00", label: "Y", start: "17:00" },
    { blockedBy: ["Y"], end: "18:40", label: "X", start: "18:10" },
  ])) {
    expect(links(layout)).toEqual([
      { at: [t("18:00"), t("18:10")], link: "Y > X", warning: false },
    ]);
  }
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

// R2: Y has no estimate, so its end is not known; X waits on it and names it.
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

test("a started X with no estimate says No estimate even when Y's end is unknown", () => {
  for (const layout of bothCharts([
    { label: "Y" },
    { blockedBy: ["Y"], label: "X", start: "18:00" },
  ])) {
    expect(drawing(layout)).toEqual({
      X: { actual: [t("18:00"), t("19:00")], reason: "no-estimate" },
      Y: { reason: "no-estimate" },
    });
    expect(layout.arrows).toEqual([]);
  }
});

// An issue row with no known end holds up a row blocked by it.
test("X blocked by an open issue row", () => {
  const layout = chartOf(
    issueRows(
      [
        issue("CORE-9", { title: "The open issue" }),
        issue("CORE-X", { blocked_by: ["CORE-9"], title: "X" }),
      ],
      new Map([["CORE-X", { estimate: 30 }]])
    )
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

// R3: X started while Y, which it is blocked by, is open: the arrow runs from Y's planned end
// back to X's actual start, in the warning colour.
test("X started, blocked by an open Y", () => {
  for (const layout of bothCharts([
    { estimate: 120, label: "Y", start: "18:00" },
    { blockedBy: ["Y"], estimate: 30, label: "X", start: "18:30" },
  ])) {
    expect(drawing(layout)).toEqual({
      X: { actual: [t("18:30"), t("19:00")], end: t("19:00"), planned: [t("18:30"), t("19:00")] },
      Y: { actual: [t("18:00"), t("19:00")], end: t("20:00"), planned: [t("18:00"), t("20:00")] },
    });
    expect(links(layout)).toEqual([{ at: [t("20:00"), t("18:30")], link: "Y > X", warning: true }]);
  }
});

// R3: an arrow is drawn where a shape of each of its rows meets it.
test("an arrow is drawn only where both of its ends are drawn", () => {
  const layout = chartOf(
    asIssues([
      { estimate: 60, label: "Y" },
      { blockedBy: ["Y"], label: "X" },
      { blockedBy: ["Y"], estimate: 30, label: "W" },
      { label: "V" },
      { blockedBy: ["V"], estimate: 30, label: "U" },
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

// An issue whose close is known and whose start is not draws no shape, so no arrow leaves it,
// though X plans from its close. It says it ended there with no start recorded.
test("an issue row with a close and no start draws no shape and no arrow", () => {
  const layout = chartOf(
    issueRows(
      [
        issue("CORE-9", { closed_at: clock("18:00"), title: "The closed issue" }),
        issue("CORE-X", { blocked_by: ["CORE-9"], title: "X" }),
      ],
      new Map([["CORE-X", { estimate: 30 }]])
    )
  );
  expect(drawing(layout)).toEqual({
    "The closed issue": { end: t("18:00"), reason: "no-start" },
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
});

// R2 and R5: rows that depend on each other are one cycle, one line with no bar; each of its rows
// plans from its dependency outside the cycle, and what depends on the cycle plans from its rows'
// ends. Each adapter's cycle is found by the same walk.
test("a cycle of two", () => {
  const sketch: readonly Sketch[] = [
    { estimate: 60, label: "D" },
    { blockedBy: ["B", "D"], estimate: 30, label: "A" },
    { blockedBy: ["A"], estimate: 45, label: "B" },
    { blockedBy: ["B"], estimate: 15, label: "C" },
  ];
  for (const layout of bothCharts(sketch)) {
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

// R2 and R5: the walk stands X below the Y it is blocked by, and X's times are the same in either
// order of the rows.
test("X handed over before the Y it is blocked by", () => {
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

/** The date `at` reads in `zone`, as whole days since 1970-01-01. Apart from the chart's code:
 *  Intl reads the date, and `setUTCFullYear`, which takes every year as written, puts a date at
 *  its UTC midnight. */
function localDay(at: number, zone: string): number {
  const parts = new Intl.DateTimeFormat("en-US", {
    day: "numeric",
    month: "numeric",
    timeZone: zone,
    year: "numeric",
  }).formatToParts(at);
  const field = (type: Intl.DateTimeFormatPartTypes): number =>
    Number(parts.find((part) => part.type === type)?.value);
  const midnight = new Date(0);
  midnight.setUTCFullYear(field("year"), field("month") - 1, field("day"));
  return midnight.getTime() / DAY;
}

function atMidnight(at: number, zone: string): boolean {
  const wall = new Intl.DateTimeFormat("en-US", {
    hour: "2-digit",
    hourCycle: "h23",
    minute: "2-digit",
    second: "2-digit",
    timeZone: zone,
  }).format(at);
  return at % 1000 === 0 && wall === "00:00:00";
}

/** The date of the first midnight on `axis` in `zone`: the date of its start where the start is
 *  that midnight, else the date after. */
function firstDay(axis: GanttAxis, zone: string): number {
  return localDay(axis.from, zone) + (atMidnight(axis.from, zone) ? 0 : 1);
}

/** An oracle for R4's day ticks, apart from the chart's code: how many ticks `days` calendar
 *  days apart, from the first midnight on `axis`, stand on it in `zone`, counted one by one. In
 *  UTC and in Los Angeles each date has its midnight, so a date's midnight is on the axis from
 *  `firstDay` to the date `axis.to` reads. */
function oracleTicks(axis: GanttAxis, days: number, zone: string): number {
  const last = localDay(axis.to, zone);
  let count = 0;
  for (let day = firstDay(axis, zone); day <= last; day += days) count += 1;
  return count;
}

/**
 * R4 where no fixed step fits: the ticks stand the smallest whole multiple of 28 days apart that
 * puts at most `most` on the axis, at local midnights from the first midnight on it. By
 * `oracleTicks`, 7 days lays more than `most`, and so does each finer step, whose ticks hold
 * each tick of 7 days; the chart's multiple lays as many ticks as the chart drew, at most
 * `most`; and the multiple of 28 days before it lays more than `most`.
 */
function expectSmallestFourWeeks(layout: GanttLayout, most: number, zone: string): void {
  const { axis } = layout;
  const days = axis.step / DAY;
  expect(days % 28, `${days} days is a whole multiple of 28 days`).toBe(0);
  expect(days).toBeGreaterThanOrEqual(28);
  expect(oracleTicks(axis, 7, zone), "7 days lays more ticks than allowed").toBeGreaterThan(most);
  expect(axis.ticks.length).toBeLessThanOrEqual(most);
  expect(axis.ticks.length, `the ticks ${days} days apart`).toBe(oracleTicks(axis, days, zone));
  if (days > 28) {
    expect(
      oracleTicks(axis, days - 28, zone),
      `${days - 28} days lays more than ${most} ticks`
    ).toBeGreaterThan(most);
  }
  const first = firstDay(axis, zone);
  for (const [index, tick] of axis.ticks.entries()) {
    expect(tick.day).toBe(true);
    expect(atMidnight(tick.at, zone), `${iso(tick.at)} is a local midnight`).toBe(true);
    expect(localDay(tick.at, zone)).toBe(first + index * days);
  }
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
  expect(hours.due, "the due mark stands at the end of the due day").toBe(
    Date.parse("2026-11-26T08:00:00Z")
  );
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

// R4: from now to the end of 2027-01-03 in Los Angeles, a day apart takes 41 ticks, more than 12,
// and a week apart takes 6, at the local midnights from 2026-11-25.
test("a span of six weeks has ticks 7 days apart, at the local midnights", () => {
  const layout = chartOf(asIssues([{ estimate: 60, label: "A" }]), { due: "2027-01-03" });
  expect(layout.axis.step).toBe(7 * DAY);
  expect(ticksOf(layout)).toEqual([
    "2026-11-25T08:00:00.000Z day",
    "2026-12-02T08:00:00.000Z day",
    "2026-12-09T08:00:00.000Z day",
    "2026-12-16T08:00:00.000Z day",
    "2026-12-23T08:00:00.000Z day",
    "2026-12-30T08:00:00.000Z day",
  ]);
});

/** One row from 2025-01-01T12:00Z, 04:00 in Los Angeles, to its close at 18:00 on 2026-11-24:
 *  with now, a span of two years over four clock changes. */
function twoYears(): readonly GanttRow[] {
  return asIssues([{ end: "18:00", label: "A" }]).map((row) => ({
    ...row,
    start: Date.parse("2025-01-01T12:00:00Z"),
  }));
}

// R4: where no fixed step fits, the ticks stand the smallest whole multiple of 28 days apart
// that does. The 691 days from 2025-01-02 to 2026-11-24 take 25 ticks 28 days apart, 13 ticks
// 56 days apart and 9 ticks 84 days apart.
test("a span of two years has ticks 84 days apart, the smallest whole multiple of 28 days that puts at most 12 on it", () => {
  const layout = chartOf(twoYears());
  expect(layout.axis.step).toBe(84 * DAY);
  const ticks = layout.axis.ticks;
  expect(ticks.length).toBe(9);
  expect(iso(ticks[0]?.at ?? 0), "the first midnight on the axis").toBe("2025-01-02T08:00:00.000Z");
  for (const [index, tick] of ticks.entries()) {
    expect(tick.day).toBe(true);
    expect(laWallTime(tick.at)).toBe("00:00");
    const before = ticks[index - 1];
    if (before !== undefined) {
      expect(Math.round((tick.at - before.at) / DAY), "84 days after the tick before").toBe(84);
    }
  }
  expectSmallestFourWeeks(layout, 12, ZONE);
});

// R4: a due date is any day from 0001-01-01 to 9999-12-31 (`parseIssueDueDate`), and the due
// mark stands at the end of that day. `Date.UTC` reads the years 0 to 99 as 1900 to 1999, which
// would put the marks of 0001-01-01 and 0099-12-31 at 1901-01-02 and 2000-01-01. With the step
// fixed at 28 days, 9999-12-31 would put 104,005 ticks on the axis.
test("in UTC with now at 2026-11-24T19:00:00Z, the due dates 9999-12-31, 0001-01-01 and 0099-12-31", () => {
  const rows = asIssues([{ estimate: 60, label: "A" }]);
  for (const [due, end] of [
    ["9999-12-31", "+010000-01-01T00:00:00.000Z"],
    ["0001-01-01", "0001-01-02T00:00:00.000Z"],
    ["0099-12-31", "0100-01-01T00:00:00.000Z"],
  ] as const) {
    const where = `with the due date ${due}`;
    const layout = chartOf(rows, { due, timeZone: "UTC" });
    expect(
      layout.due === undefined ? undefined : iso(layout.due),
      `${where} the due mark stands at the end of that day`
    ).toBe(end);
    expect(layout.now).toBe(NOW);
    expect(
      [iso(layout.axis.from), iso(layout.axis.to)],
      `${where} the axis holds A, now and the due mark`
    ).toEqual(Date.parse(end) > NOW ? [t("19:00"), end] : [end, t("20:00")]);
    expect(layout.axis.ticks.length, `${where} at most 12 ticks`).toBeLessThanOrEqual(12);
    expectSmallestFourWeeks(layout, 12, "UTC");
    const none = chartOf(rows, { due, ticks: 0, timeZone: "UTC" });
    expect(none.axis.ticks, `${where} and 0 ticks allowed, the axis has no tick`).toEqual([]);
    expect([none.axis.from, none.axis.to, none.due, none.now]).toEqual([
      layout.axis.from,
      layout.axis.to,
      layout.due,
      layout.now,
    ]);
  }
});

// R4: the multiple is the smallest that fits for each number of ticks allowed, not merely one
// that fits, on the span to the due date 9999-12-31 in UTC and on the two years in Los Angeles.
test("ticks the smallest whole multiple of 28 days apart for each number allowed from 1 to 12", () => {
  const rows = asIssues([{ estimate: 60, label: "A" }]);
  for (let most = 1; most <= 12; most += 1) {
    expectSmallestFourWeeks(
      chartOf(rows, { due: "9999-12-31", ticks: most, timeZone: "UTC" }),
      most,
      "UTC"
    );
    expectSmallestFourWeeks(chartOf(twoYears(), { ticks: most }), most, ZONE);
  }
});

// R4 counts calendar days. From midnight on 1 January 2025 in Los Angeles (PST) to the midnight
// 168 days later (18 June, PDT) is an hour short of 168 times 24 hours, and ticks 28 days apart
// still lay 7, the last at the axis's end: so 6 allowed take 56 days there, and 28 days a day
// sooner.
test("over a clock change, a tick at the axis's end counts toward the ticks allowed", () => {
  const now = Date.parse("2025-01-01T08:00:00Z");
  for (const [days, step] of [
    [167, 28],
    [168, 56],
    [169, 56],
  ] as const) {
    // The due day ends at the midnight `days` days after 1 January.
    const due = new Date(Date.UTC(2025, 0, days)).toISOString().slice(0, 10);
    const layout = chartOf([], { due, now, ticks: 6 });
    expect(layout.axis.from).toBe(now);
    expect(layout.axis.to - layout.axis.from, "an hour short").toBe(days * DAY - HOUR);
    expect(layout.axis.step, `${days} days to the due mark`).toBe(step * DAY);
    expectSmallestFourWeeks(layout, 6, ZONE);
  }
});

// R4: an axis that allows no tick has none, and keeps its span, now and the due mark: the span of
// 30 hours in Los Angeles, and one of 30 hours in UTC from now at 2026-11-24T19:00:00Z.
test("the span of 30 hours with 0 ticks allowed", () => {
  for (const [zone, rows, options] of [
    [
      ZONE,
      asIssues([{ estimate: 60, label: "A" }]),
      { due: "2026-11-25", now: Date.parse("2026-11-25T02:00:00Z") },
    ],
    ["UTC", asIssues([{ estimate: 30 * 60, label: "A" }]), {}],
  ] as const) {
    const allowed = chartOf(rows, { ...options, timeZone: zone });
    const none = chartOf(rows, { ...options, ticks: 0, timeZone: zone });
    expect(none.axis.to - none.axis.from, `in ${zone} the span`).toBe(30 * HOUR);
    expect(allowed.axis.ticks.length, `in ${zone} 12 allowed lay ticks`).toBeGreaterThan(0);
    expect(none.axis.ticks, `in ${zone} 0 allowed lay no tick`).toEqual([]);
    expect([none.axis.from, none.axis.to, none.due, none.now]).toEqual([
      allowed.axis.from,
      allowed.axis.to,
      allowed.due,
      allowed.now,
    ]);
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

// A clock change of part of an hour: Lord Howe Island moves its clock on 30 minutes at 02:00 on
// 4 October 2026 (15:30Z). From 00:30 local (14:00Z) to 13:00 local (02:00Z the next day), the
// ticks of 1 hour stand at every whole local hour, 02:00 aside, which that day does not have:
// once the change is past, a step of one hour from the tick before reads :30 and realigns.
test("a span over a clock change of 30 minutes stands its ticks at whole local hours", () => {
  const zone = "Australia/Lord_Howe";
  const from = Date.parse("2026-10-03T14:00:00Z");
  const to = Date.parse("2026-10-04T02:00:00Z");
  const layout = chartOf([{ dependsOn: [], end: to, key: "A", label: "A", start: from }], {
    now: to,
    timeZone: zone,
  });
  const wall = new Intl.DateTimeFormat("en-US", {
    hour: "2-digit",
    hourCycle: "h23",
    minute: "2-digit",
    timeZone: zone,
  });
  expect([wall.format(layout.axis.from), wall.format(layout.axis.to)]).toEqual(["00:30", "13:00"]);
  expect(layout.axis.step).toBe(HOUR);
  expect(layout.axis.ticks.map((tick) => wall.format(tick.at))).toEqual([
    "01:00",
    "03:00",
    "04:00",
    "05:00",
    "06:00",
    "07:00",
    "08:00",
    "09:00",
    "10:00",
    "11:00",
    "12:00",
    "13:00",
  ]);
  expect(ticksOf(layout).slice(0, 3)).toEqual([
    "2026-10-03T14:30:00.000Z",
    "2026-10-03T16:00:00.000Z",
    "2026-10-03T17:00:00.000Z",
  ]);
});

// R4 where the clock skips midnight: a day starts at its first instant. On 6 September 2026 the
// clock in Santiago goes from 00:00 -04 to 01:00 -03 at 04:00Z, so the due day 5 September ends
// there, and the day's ticks stand there and name 6 September. Havana skips the midnight of
// 8 March at 05:00Z; Cairo, east of UTC, starts 24 April at 01:00 +03, 22:00Z the day before.
test("a due day before a midnight gap ends where the next day starts, and that start is a dated tick", () => {
  const santiago = "America/Santiago";
  const start = Date.parse("2026-09-06T04:00:00Z");
  const dueOf = (timeZone: string, due: string, now: string) =>
    chartOf([], { due, now: Date.parse(now), timeZone }).due;
  expect(dueOf(santiago, "2026-09-05", "2026-09-04T04:00:00Z")).toBe(start);
  expect(dueOf("America/Havana", "2026-03-07", "2026-03-06T05:00:00Z")).toBe(
    Date.parse("2026-03-08T05:00:00Z")
  );
  expect(dueOf("Africa/Cairo", "2026-04-23", "2026-04-23T20:00:00Z")).toBe(
    Date.parse("2026-04-23T22:00:00Z")
  );
  const daily = chartOf([], {
    due: "2026-09-10",
    now: Date.parse("2026-09-01T12:00:00Z"),
    timeZone: santiago,
  });
  expect(daily.axis.step).toBe(DAY);
  expect(ticksOf(daily)).toEqual([
    "2026-09-02T04:00:00.000Z day",
    "2026-09-03T04:00:00.000Z day",
    "2026-09-04T04:00:00.000Z day",
    "2026-09-05T04:00:00.000Z day",
    "2026-09-06T04:00:00.000Z day",
    "2026-09-07T03:00:00.000Z day",
    "2026-09-08T03:00:00.000Z day",
    "2026-09-09T03:00:00.000Z day",
    "2026-09-10T03:00:00.000Z day",
    "2026-09-11T03:00:00.000Z day",
  ]);
});

// The hour ticks of that day: the tick at its first instant names its date, though its hour reads
// 01:00, and so does Cairo's; a step of 3 hours, which no tick at 01:00 meets, still draws one
// there, as every other day draws its 00:00.
test("an hour tick at the first instant of a day whose midnight the clock skips names its date", () => {
  const across = (timeZone: string, from: string, to: string) =>
    chartOf(
      [{ dependsOn: [], end: Date.parse(to), key: "A", label: "A", start: Date.parse(from) }],
      { now: Date.parse(to), timeZone }
    );
  const hourly = across("America/Santiago", "2026-09-06T02:00:00Z", "2026-09-06T06:00:00Z");
  expect(hourly.axis.step).toBe(HOUR);
  expect(ticksOf(hourly)).toEqual([
    "2026-09-06T02:00:00.000Z",
    "2026-09-06T03:00:00.000Z",
    "2026-09-06T04:00:00.000Z day",
    "2026-09-06T05:00:00.000Z",
    "2026-09-06T06:00:00.000Z",
  ]);
  const cairo = across("Africa/Cairo", "2026-04-23T20:00:00Z", "2026-04-23T23:00:00Z");
  expect(ticksOf(cairo)).toEqual([
    "2026-04-23T20:00:00.000Z",
    "2026-04-23T21:00:00.000Z",
    "2026-04-23T22:00:00.000Z day",
    "2026-04-23T23:00:00.000Z",
  ]);
  const santiagoDay = (ticks: number) =>
    chartOf([], {
      due: "2026-09-06",
      now: Date.parse("2026-09-05T22:00:00Z"),
      ticks,
      timeZone: "America/Santiago",
    });
  const threeHours = santiagoDay(12);
  expect(threeHours.axis.step).toBe(3 * HOUR);
  expect(ticksOf(threeHours)).toEqual([
    "2026-09-05T22:00:00.000Z",
    "2026-09-06T01:00:00.000Z",
    "2026-09-06T04:00:00.000Z day",
    "2026-09-06T06:00:00.000Z",
    "2026-09-06T09:00:00.000Z",
    "2026-09-06T12:00:00.000Z",
    "2026-09-06T15:00:00.000Z",
    "2026-09-06T18:00:00.000Z",
    "2026-09-06T21:00:00.000Z",
    "2026-09-07T00:00:00.000Z",
    "2026-09-07T03:00:00.000Z day",
  ]);
  // The day-start tick counts toward the ticks allowed: 11 allowed keep the step of 3 hours, and
  // 10 allowed, which its 11 ticks pass, take the step of 6 hours.
  expect(santiagoDay(11).axis.step).toBe(3 * HOUR);
  expect(santiagoDay(10).axis.step).toBe(6 * HOUR);
});

// R4 where a clock change moves the hour grid off a midnight that exists: Singapore moved from
// +07:30 to +08 at 23:30 on 31 December 1981, 16:00Z, so 1 January 1982 starts at 00:00 +08. A
// step of one hour from 23:00 +07:30 reads 00:30, so without its own candidate the day start has
// no tick. A day start on a whole local hour carries a dated tick at every hour step, and the
// grid follows it. Kathmandu's 1 January 1986 starts at 00:15 +05:45 (18:30Z the day before),
// off the whole hour, and gets none.
test("a day start on a whole local hour that the hour grid steps over is a dated tick at every hour step", () => {
  const across = (timeZone: string, from: string, to: string, ticks = 12) =>
    chartOf(
      [{ dependsOn: [], end: Date.parse(to), key: "A", label: "A", start: Date.parse(from) }],
      { now: Date.parse(to), ticks, timeZone }
    );
  const hourly = across("Asia/Singapore", "1981-12-31T13:30:00Z", "1981-12-31T19:00:00Z");
  expect(hourly.axis.step).toBe(HOUR);
  expect(ticksOf(hourly)).toEqual([
    "1981-12-31T13:30:00.000Z",
    "1981-12-31T14:30:00.000Z",
    "1981-12-31T15:30:00.000Z",
    "1981-12-31T16:00:00.000Z day",
    "1981-12-31T17:00:00.000Z",
    "1981-12-31T18:00:00.000Z",
    "1981-12-31T19:00:00.000Z",
  ]);
  const threeHours = across("Asia/Singapore", "1981-12-31T10:30:00Z", "1981-12-31T22:00:00Z", 6);
  expect(threeHours.axis.step).toBe(3 * HOUR);
  expect(ticksOf(threeHours)).toEqual([
    "1981-12-31T10:30:00.000Z",
    "1981-12-31T13:30:00.000Z",
    "1981-12-31T16:00:00.000Z day",
    "1981-12-31T19:00:00.000Z",
    "1981-12-31T22:00:00.000Z",
  ]);
  // The axis starts a quarter hour before the change: the first whole hour after it is the day
  // start itself.
  const late = across("Asia/Singapore", "1981-12-31T15:45:00Z", "1981-12-31T18:00:00Z");
  expect(ticksOf(late)).toEqual([
    "1981-12-31T16:00:00.000Z day",
    "1981-12-31T17:00:00.000Z",
    "1981-12-31T18:00:00.000Z",
  ]);
  const kathmandu = across("Asia/Kathmandu", "1985-12-31T16:30:00Z", "1985-12-31T21:15:00Z");
  expect(ticksOf(kathmandu)).toEqual([
    "1985-12-31T16:30:00.000Z",
    "1985-12-31T17:30:00.000Z",
    "1985-12-31T19:15:00.000Z",
    "1985-12-31T20:15:00.000Z",
    "1985-12-31T21:15:00.000Z",
  ]);
});

test("a due day before a midnight the clock repeats ends at the first midnight, and that midnight is a dated tick", () => {
  // On 29 October 2021 Amman's clock goes back from 01:00 +03 to 00:00 +02 at 22:00Z, so midnight
  // comes at 21:00Z and again at 22:00Z: the day starts at 21:00Z.
  const timeZone = "Asia/Amman";
  const start = Date.parse("2021-10-28T21:00:00Z");
  expect(
    chartOf([], { due: "2021-10-28", now: Date.parse("2021-10-28T12:00:00Z"), timeZone }).due
  ).toBe(start);
  const hourly = chartOf(
    [{ dependsOn: [], end: start + 2 * HOUR, key: "A", label: "A", start: start - 2 * HOUR }],
    { now: start + 2 * HOUR, timeZone }
  );
  expect(ticksOf(hourly)).toEqual([
    "2021-10-28T19:00:00.000Z",
    "2021-10-28T20:00:00.000Z",
    "2021-10-28T21:00:00.000Z day",
    "2021-10-28T22:00:00.000Z",
    "2021-10-28T23:00:00.000Z",
  ]);
});

// Apia skipped 30 December 2011: its clock went from 24:00 on the 29th at -10 to 00:00 on the 31st
// at +14, at 2011-12-30T10:00Z. A date that does not exist gets no tick, so no two ticks stand at
// one instant, and the tick where the date jumps stands on 31 December.
test("a date the clock skips whole gets no tick of its own", () => {
  const timeZone = "Pacific/Apia";
  const daily = chartOf([], {
    due: "2012-01-01",
    now: Date.parse("2011-12-27T12:00:00Z"),
    ticks: 6,
    timeZone,
  });
  expect(daily.axis.step).toBe(DAY);
  expect(ticksOf(daily)).toEqual([
    "2011-12-28T10:00:00.000Z day",
    "2011-12-29T10:00:00.000Z day",
    "2011-12-30T10:00:00.000Z day",
    "2011-12-31T10:00:00.000Z day",
    "2012-01-01T10:00:00.000Z day",
  ]);
});

// R4 holds the due mark from 0001-01-01. In Los Angeles, at its local mean time of -7:52:58, that
// day ends at 0001-01-02T07:52:58Z, and the hours before its start read the year before year 1.
test("a due day of 0001-01-01 west of UTC ends at the next local midnight", () => {
  expect(chartOf([], { due: "0001-01-01" }).due).toBe(Date.parse("0001-01-02T07:52:58Z"));
});

test("a span shorter than one hour is drawn one hour long", () => {
  const layout = chartOf(asIssues([{ estimate: 20, label: "A" }]));
  expect([iso(layout.axis.from), iso(layout.axis.to)]).toEqual([t("19:00"), t("20:00")]);
  expect(layout.axis.step).toBe(HOUR);
  expect(ticksOf(layout)).toEqual([t("19:00"), t("20:00")]);
});

// R6: a Legion task's actual start is the start of its earliest record. The first test of
// INFRA-5519's captured read: `dispatch api --path /api/v1/issues/INFRA-5519/steps`, read on
// 2026-11-30.
test("one task with two records, the second still running", () => {
  const chart = capturedTask(capturedSteps("INFRA-5519"), "chart");
  expect(chart.steps?.map((one) => one.ended_at === null)).toEqual([false, true]);
  const rows = planTaskRows({
    issue: theIssue(),
    blocks: blocks({ chart: 600 }),
    steps: steps(chart),
    tasks: [task("chart", { text: "Chart" })],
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
    blocks: [],
    steps: steps({ ...captured, steps: ran }),
    tasks: [task("a", { text: "A" })],
  });
  expect(row?.start).toBe(Date.parse("2026-11-30T08:28:32.751759Z"));
  expect(row?.end, "no actual end").toBeUndefined();
  expect(drawing(chartOf(row === undefined ? [] : [row], { now: CAPTURED_NOW })).A?.actual).toEqual(
    ["2026-11-30T08:28:32.751Z", "2026-11-30T14:00:00.000Z"]
  );
});

test("one whose last record is a merge that passed", () => {
  const captured = capturedSteps("INFRA-3863");
  expect(capturedTask(captured, "a").steps?.at(-1)?.kind).toBe("merge");
  const [row] = planTaskRows({
    issue: theIssue(INFRA_3863_CLOSED),
    blocks: [],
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
    blocks: [],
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
      blocks: blocks({ t1: 30 }),
      steps: captured,
      tasks: [task("t1", { text: "T1" })],
    })
  );
  expect(drawing(layout)).toEqual({ T1: { end: t("19:30"), planned: [t("19:00"), t("19:30")] } });
  const empty = chartOf(
    planTaskRows({
      issue: theIssue(),
      blocks: blocks({ t1: 30 }),
      steps: steps({ document: null, needs: null, steps: [], task: "t1" }),
      tasks: [task("t1", { text: "T1" })],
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
    blocks: [],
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
});

test("the run that makes the plan is one named row, which ends when the plan is made", () => {
  const planning = { generation: 0, role: "planner", step: 1, task: "@plan" } as const;
  const taken = stepRecord({
    ...planning,
    agent: "",
    ended_at: null,
    id: "taken",
    model: "",
    result: "",
    started_at: clock("17:00"),
  });
  const made = stepRecord({
    ...planning,
    ended_at: clock("17:30"),
    id: "made",
    started_at: clock("17:00"),
  });
  const draw = (...records: StepRecord[]) =>
    drawing(
      chartOf(
        planTaskRows({
          blocks: undefined,
          issue: { ...theIssue(), artifacts: [] },
          steps: steps({ document: null, needs: null, steps: records, task: "@plan" }),
          tasks: [],
        })
      )
    );
  expect(draw(taken)).toEqual({
    "The plan": { actual: [t("17:00"), t("19:00")], reason: "no-estimate" },
  });
  expect(draw(made)).toEqual({
    "The plan": { actual: [t("17:00"), t("17:30")], end: t("17:30"), reason: "no-estimate" },
  });
  expect(draw(made, { ...taken, started_at: clock("18:00") })).toEqual({
    "The plan": { actual: [t("17:00"), t("19:00")], reason: "no-estimate" },
  });
});

// The first test of INFRA-4116's captured read: `dispatch api --path
// /api/v1/issues/INFRA-4116/steps`, read on 2026-11-30.
test("a task id that names no plan task", () => {
  const captured = capturedSteps("INFRA-4116");
  const rows = planTaskRows({
    issue: theIssue(),
    blocks: blocks({ t1: 30 }),
    steps: captured,
    tasks: [task("t1", { text: "T1" })],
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

// R6: in INFRA-5519's captured read, its architect replaced `default` with an owner's plan, whose
// task started after `default` stopped, so `default` ends where it stopped.
test("the task default whose newest record ended with the result stopped, and a task that started after that end", () => {
  const captured = capturedSteps("INFRA-5519");
  const rows = planTaskRows({
    issue: theIssue(),
    blocks: blocks({ chart: 600 }),
    steps: captured,
    tasks: [task("chart", { text: "Chart" })],
  });
  expect(rows.map((row) => [row.key, row.label, row.start, row.end])).toEqual([
    [taskId("chart"), "Chart", Date.parse("2026-11-30T10:55:55.67991Z"), undefined],
    [
      "default",
      PLAN_WORDS.legion_run,
      Date.parse("2026-11-30T08:28:32.993262Z"),
      Date.parse("2026-11-30T10:17:32.13038893Z"),
    ],
  ]);
  expect(drawing(chartOf(rows, { now: CAPTURED_NOW }))[PLAN_WORDS.legion_run]?.actual).toEqual([
    "2026-11-30T08:28:32.993Z",
    "2026-11-30T10:17:32.130Z",
  ]);
});

// R6: once its architect replaced `default`, the issue runs an owner's plan, so a plan task with
// no Legion task of its own has not started: `default` no longer carries it, and it plans from now
// and stays open, as R2 says of a row blocked by nothing with no start.
test("a replaced default carries no plan task: a second plan task with no Legion task plans from now and is open", () => {
  const rows = planTaskRows({
    issue: theIssue(),
    blocks: blocks({ chart: 600, later: 60 }),
    steps: capturedSteps("INFRA-5519"),
    tasks: [task("chart", { text: "Chart" }), task("later", { text: "Later" })],
  });
  expect(rows.find((row) => row.key === taskId("later"))).toEqual({
    dependsOn: [],
    estimate: 60,
    key: taskId("later"),
    label: "Later",
  });
  const drawn = drawing(chartOf(rows, { now: CAPTURED_NOW }));
  expect(drawn.Later).toEqual({
    actual: undefined,
    end: "2026-11-30T15:00:00.000Z",
    overrun: undefined,
    planned: ["2026-11-30T14:00:00.000Z", "2026-11-30T15:00:00.000Z"],
    reason: undefined,
  });
  expect(drawn[PLAN_WORDS.legion_run]?.end).toBe("2026-11-30T10:17:32.130Z");
});

// The stopped rule reads a task's newest record: a `default` that passed a step and then stopped
// ends at its stopped record once a later task started, and carries no plan task.
test("a replaced default whose step passed before its stopped record ends at the stopped record and carries no plan task", () => {
  const captured = capturedSteps("INFRA-5519");
  const stopped = capturedTask(captured, "default");
  const passed = record(
    "default",
    "step",
    "2026-11-30T07:00:00Z",
    "2026-11-30T08:00:00Z",
    "passed"
  );
  const rows = planTaskRows({
    issue: theIssue(),
    blocks: blocks({ chart: 600, later: 60 }),
    steps: steps(
      { ...stopped, steps: [passed, ...(stopped.steps ?? [])] },
      capturedTask(captured, "chart")
    ),
    tasks: [task("chart", { text: "Chart" }), task("later", { text: "Later" })],
  });
  expect(rows.find((row) => row.key === "default")).toMatchObject({
    end: Date.parse("2026-11-30T10:17:32.130Z"),
    start: Date.parse("2026-11-30T07:00:00Z"),
  });
  expect(
    rows.find((row) => row.key === taskId("later")),
    "the plan task with no Legion task has no start, nothing to plan from and no end"
  ).toEqual({ dependsOn: [], estimate: 60, key: taskId("later"), label: "Later" });
  const drawn = drawing(chartOf(rows, { now: CAPTURED_NOW }));
  expect(drawn.Later?.planned).toEqual(["2026-11-30T14:00:00.000Z", "2026-11-30T15:00:00.000Z"]);
  expect(drawn.Later?.actual).toBeUndefined();
});

test("a stopped last record with no task started after it: the task is open", () => {
  const stopped = capturedTask(capturedSteps("INFRA-5519"), "default");
  expect(stopped.steps?.at(-1)?.result).toBe("stopped");
  const rows = planTaskRows({
    issue: theIssue(),
    blocks: [],
    steps: steps(stopped),
    tasks: [],
  });
  expect(rows.map((row) => [row.key, row.end])).toEqual([["default", undefined]]);
  // A task started before the stop replaces nothing, though a later record of it starts after:
  // a task starts at its first record.
  const earlier = {
    document: null,
    needs: null,
    steps: [
      record("t9", "step", "2026-11-30T09:00:00Z", "2026-11-30T09:30:00Z", "passed"),
      record("t9", "step", "2026-11-30T11:00:00Z", null, ""),
    ],
    task: "t9",
  };
  const both = planTaskRows({
    issue: theIssue(),
    blocks: [],
    steps: steps(stopped, earlier),
    tasks: [],
  });
  expect(both.map((row) => [row.key, row.end])).toEqual([
    ["default", undefined],
    ["t9", undefined],
  ]);
});

// R6: a task is open while it waits or is held. Only a stopped newest record is ended by a later
// task's start; a `default` whose one step record passed or failed stays open after `chart` starts.
test("a newest record that passed or failed is not ended by a later task's start: the task is open", () => {
  const captured = capturedSteps("INFRA-5519");
  const stopped = capturedTask(captured, "default");
  for (const result of ["passed", "failed"] as const) {
    const held = {
      ...stopped,
      steps: (stopped.steps ?? []).map((one) => ({ ...one, result })),
    };
    const rows = planTaskRows({
      issue: theIssue(),
      blocks: blocks({ chart: 600 }),
      steps: steps(held, capturedTask(captured, "chart")),
      tasks: [task("chart", { text: "Chart" })],
    });
    const row = rows.find((one) => one.key === "default");
    expect([row?.start, row?.end], `a newest record that ${result}`).toEqual([
      Date.parse("2026-11-30T08:28:32.993262Z"),
      undefined,
    ]);
  }
});

// A failed or stopped merge, or a step after a passed merge, means the work goes on; a retro, before
// or after a passed merge, changes nothing; a failed merge after a passed one leaves the task ended
// at the passed one; and a second passed merge after a step ends the task again. No failed or
// stopped merge record was found among the issues read on 2026-11-30, so the case is built from
// INFRA-3863's passed merge record with its result changed, the retro after the merge from its
// retro record moved past the merge's end, and the later merges from its merge record moved past
// it.
test("a task's merge records: its newest passed merge ends it, with a retro before or after it or a failed merge after it; a failed, stopped or running merge, or a step after a passed merge, does not", () => {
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
  const retroAfter: StepRecord = {
    ...retro,
    ended_at: "2026-11-30T10:50:00Z",
    started_at: "2026-11-30T10:36:00Z",
  };
  const mergedAgain: StepRecord = {
    ...merge,
    ended_at: "2026-11-30T10:55:00Z",
    started_at: "2026-11-30T10:50:00Z",
  };
  const doneAgain: StepRecord = { ...again, ended_at: "2026-11-30T10:50:00Z", result: "passed" };
  const failedAfter: StepRecord = {
    ...merge,
    ended_at: "2026-11-30T10:45:00Z",
    result: "failed",
    started_at: "2026-11-30T10:40:00Z",
  };
  const endOf = (records: readonly StepRecord[]) =>
    planTaskRows({
      issue: theIssue(),
      blocks: [],
      steps: steps({ ...captured, steps: [...records] }),
      tasks: [task("a", { text: "A" })],
    })[0]?.end;
  expect(endOf([step, retro, failed]), "a failed merge record last").toBeUndefined();
  expect(endOf([step, retro, failed, again]), "a failed merge record, then a step").toBeUndefined();
  expect(
    endOf([step, retro, { ...merge, result: "stopped" }]),
    "a stopped merge record last"
  ).toBeUndefined();
  expect(endOf([step, retro, merge, again]), "a passed merge record, then a step").toBeUndefined();
  expect(
    endOf([step, retro, { ...merge, ended_at: null, result: "" }]),
    "a running merge"
  ).toBeUndefined();
  const merged = Date.parse("2026-11-30T10:35:09.068040274Z");
  expect(endOf([step, retro, merge]), "a retro, then a passed merge").toBe(merged);
  expect(endOf([step, merge, retroAfter]), "a passed merge, then a retro").toBe(merged);
  expect(endOf([step, retro, merge, failedAfter]), "a passed merge, then a failed merge").toBe(
    merged
  );
  expect(
    endOf([step, retro, merge, doneAgain, mergedAgain]),
    "a passed merge, a step, then a second passed merge"
  ).toBe(Date.parse("2026-11-30T10:55:00Z"));
});

test("a first record with no start: the actual start is the earliest start", () => {
  const captured = capturedTask(capturedSteps("INFRA-4116"), "t-several-merges");
  const [first, ...rest] = captured.steps ?? [];
  if (first === undefined) throw new Error("INFRA-4116's read holds a record");
  const [row] = planTaskRows({
    issue: theIssue(),
    blocks: [],
    steps: steps({ ...captured, steps: [{ ...first, started_at: null }, ...rest] }),
    tasks: [],
  });
  expect(row?.start).toBe(Date.parse("2026-11-28T19:34:50.196923Z"));
});

// A Legion task gives its times to the task of its block id in the plan document alone.
test("a block of the spec with a Legion task's id matches nothing", () => {
  const rows = planTaskRows({
    issue: theIssue(),
    blocks: blocks({ t9: 45 }),
    steps: steps({
      document: null,
      needs: null,
      steps: [record("t9", "step", clock("17:00"), null, "")],
      task: "t9",
    }),
    tasks: [
      { ...task("t9", { text: "The spec's t9" }), id: blockNodeId("spec", "t9") },
      task("t1", { text: "T1" }),
    ],
  });
  expect(rows.map((row) => [row.key, row.start, row.estimate])).toEqual([
    [blockNodeId("spec", "t9"), undefined, undefined],
    [taskId("t1"), undefined, undefined],
    ["t9", Date.parse(clock("17:00")), undefined],
  ]);
});

// R6: the plan's tasks that Legion does not run on their own plan from the actual start of
// Legion's run.
test("the plan's tasks with no Legion task of their own plan from Legion's run's start", () => {
  const layout = chartOf(
    planTaskRows({
      issue: theIssue(),
      blocks: blocks({ t1: 30, t2: 30 }),
      steps: steps({
        document: null,
        needs: null,
        steps: [record("default", "step", clock("17:00"), null, "")],
        task: "default",
      }),
      tasks: [task("t1", { text: "T1" }), task("t2", { chips: needs("t1"), text: "T2" })],
    })
  );
  expect(drawing(layout)).toEqual({
    [PLAN_WORDS.legion_run]: { actual: [t("17:00"), t("19:00")], reason: "no-estimate" },
    T1: { end: t("19:00"), overrun: [t("17:30"), t("19:00")], planned: [t("17:00"), t("17:30")] },
    T2: { end: t("19:30"), planned: [t("19:00"), t("19:30")] },
  });
});

// The tasks Legion's run carries end when it ends; an ended task is not open, so its end is not
// held to now and it draws no overrun.
test("the tasks Legion's run carries are ended when it ends by a passed merge record", () => {
  const rows = planTaskRows({
    issue: theIssue(),
    blocks: blocks({ t1: 30, t2: 30 }),
    steps: steps({
      document: null,
      needs: null,
      steps: [
        record("default", "step", clock("17:00"), clock("17:40"), "passed"),
        record("default", "merge", clock("17:40"), clock("17:50"), "passed"),
      ],
      task: "default",
    }),
    tasks: [task("t1", { text: "T1" }), task("t2", { chips: needs("t1"), text: "T2" })],
  });
  expect(rows.map((row) => [row.label, row.plansFrom, row.ended])).toEqual([
    ["T1", Date.parse(clock("17:00")), true],
    ["T2", Date.parse(clock("17:00")), true],
    [PLAN_WORDS.legion_run, undefined, undefined],
  ]);
  expect(drawing(chartOf(rows))).toEqual({
    [PLAN_WORDS.legion_run]: {
      actual: [t("17:00"), t("17:50")],
      end: t("17:50"),
      reason: "no-estimate",
    },
    T1: { end: t("17:30"), planned: [t("17:00"), t("17:30")] },
    T2: { end: t("18:00"), planned: [t("17:30"), t("18:00")] },
  });
});

test("the tasks Legion's run carries are ended when the issue closes", () => {
  const layout = chartOf(
    planTaskRows({
      issue: theIssue(clock("18:30")),
      blocks: blocks({ t1: 30 }),
      steps: steps({
        document: null,
        needs: null,
        steps: [record("default", "step", clock("17:00"), null, "")],
        task: "default",
      }),
      tasks: [task("t1", { text: "T1" })],
    })
  );
  expect(drawing(layout)).toEqual({
    [PLAN_WORDS.legion_run]: {
      actual: [t("17:00"), t("18:30")],
      end: t("18:30"),
      reason: "no-estimate",
    },
    T1: { end: t("17:30"), planned: [t("17:00"), t("17:30")] },
  });
});

// The issue's close ends every own task that started. One that never ran - no record of its own,
// and no default that carries it - carries the close instead: it draws no planned bar and says
// it never ran.
test("an own task of a closed issue with no Legion task carries the close and says it never ran", () => {
  const rows = planTaskRows({
    issue: theIssue(clock("18:00")),
    blocks: blocks({ t1: 30, t2: 30 }),
    steps: steps({
      document: null,
      needs: null,
      steps: [record("t1", "step", clock("17:00"), null, "")],
      task: "t1",
    }),
    tasks: [task("t1", { text: "T1" }), task("t2", { chips: needs("t1"), text: "T2" })],
  });
  expect(rows.map((row) => [row.label, row.end, row.ended, row.closed])).toEqual([
    ["T1", Date.parse(clock("18:00")), undefined, undefined],
    ["T2", undefined, undefined, Date.parse(clock("18:00"))],
  ]);
  expect(drawing(chartOf(rows))).toEqual({
    T1: { actual: [t("17:00"), t("18:00")], end: t("18:00"), planned: [t("17:00"), t("17:30")] },
    T2: { reason: "not-run" },
  });
});

// Root check k5: INFRA-4063's tasks in written order and its steps read at read_at.
test("plan-chart-fixture.json's INFRA-4063: thirteen tasks with no estimate and Legion's run to the read", () => {
  const fixture = chartFixture();
  const readAt = Date.parse(fixture.read_at);
  const { plan_tasks: written, steps: read } = fixture["INFRA-4063"];
  const layout = chartOf(
    planTaskRows({
      issue: theIssue(),
      blocks: [],
      steps: read,
      tasks: written.map((one) =>
        task(one.id, {
          text: one.id,
          chips: needs(...one.needs),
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
  expect(drawn[PLAN_WORDS.legion_run]).toEqual({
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

// Root check k5: each fixture day is 39 minutes, rounded to the nearest minute and given
// directly as the row's estimate. All tasks are handed over in written order at read_at.
test("plan-chart-fixture.json's INFRA-1253: 65 tasks whose latest planned end is 1,453 minutes after the read", () => {
  const fixture = chartFixture();
  const readAt = Date.parse(fixture.read_at);
  const written = fixture["INFRA-1253"].plan_tasks;
  const layout = chartOf(
    written.map(
      (one): GanttRow => ({
        dependsOn: one.needs.map((id) => taskId(id)),
        estimate: Math.round(one.size_days * 39),
        key: taskId(one.id),
        label: one.id,
      })
    ),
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

/** The chart of a plan of task `s`, of an hour, and task `u`, of 30 minutes, that needs `s`, with
 *  `records` of `s` and none of `u`, on an issue closed at `closedAt` where one is given. */
function sThenU(records: StepRecord[], closedAt: string | null = null): GanttLayout {
  return chartOf(
    planTaskRows({
      blocks: blocks({ s: 60, u: 30 }),
      issue: theIssue(closedAt),
      steps: steps(
        { document: null, needs: [], steps: records, task: "s" },
        { document: null, needs: ["s"], steps: [], task: "u" }
      ),
      tasks: [task("s"), task("u", { chips: needs("s") })],
    })
  );
}

// An actual end never comes before the actual start (TD6539 F2). A step the server started at
// 19:03, after the browser's now of 19:00, draws its actual bar from 19:03 to 19:03, which the
// chart draws at its narrowest width, and plans from there. On an issue closed at 17:00, before its
// task's first record started at 18:00, the task ends at 18:00, where its actual bar starts; the
// task that needs it, which never ran, draws no planned bar and says so at the close.
test("an actual bar never ends before it starts: a start after the browser's now, or a close before the first record, ends at that start", () => {
  expect(drawing(sThenU([record("s", "step", clock("19:03"), null, "")]))).toEqual({
    "Task s.": {
      actual: [t("19:03"), t("19:03")],
      end: t("20:03"),
      planned: [t("19:03"), t("20:03")],
    },
    "Task u.": { end: t("20:33"), planned: [t("20:03"), t("20:33")] },
  });
  expect(drawing(sThenU([record("s", "step", clock("18:00"), null, "")], clock("17:00")))).toEqual({
    "Task s.": {
      actual: [t("18:00"), t("18:00")],
      end: t("18:00"),
      planned: [t("18:00"), t("19:00")],
    },
    "Task u.": { reason: "not-run" },
  });
});

// Step records land in either order (TD6539 F3). A task whose passed merge has landed and whose
// start has not is done: it draws no planned bar from now and says it ended with no start, and
// the task that needs it draws what it draws once the start has landed, its overrun included.
// Legion's run with only its end ends the tasks it carries, which then plan from nothing: no
// planned bar from now, and no "Waits on". Legion's run itself says it ended with no start, and
// each task it carries, with no record of its own, says no time is recorded for it.
test("a task with an end is done whichever record lands first: no planned bar from now, and the task after it as once both have landed", () => {
  const merge = record("s", "merge", null, clock("18:00"), "passed");
  const endFirst = drawing(sThenU([merge]));
  const both = drawing(
    sThenU([
      record("s", "step", clock("17:00"), clock("17:50"), "passed"),
      record("s", "merge", clock("17:50"), clock("18:00"), "passed"),
    ])
  );
  expect(endFirst["Task s."]).toEqual({ end: t("18:00"), reason: "no-start" });
  expect(both["Task u."]).toEqual({
    end: t("19:00"),
    overrun: [t("18:30"), t("19:00")],
    planned: [t("18:00"), t("18:30")],
  });
  expect(endFirst["Task u."]).toEqual(both["Task u."]);
  const carried = chartOf(
    planTaskRows({
      blocks: blocks({ a: 60, b: 30 }),
      issue: theIssue(),
      steps: steps({
        document: null,
        needs: null,
        steps: [record("default", "merge", null, clock("18:30"), "passed")],
        task: "default",
      }),
      tasks: [task("a"), task("b", { chips: needs("a") })],
    })
  );
  expect(drawing(carried)).toEqual({
    [PLAN_WORDS.legion_run]: { end: t("18:30"), reason: "no-start" },
    "Task a.": { reason: "no-time" },
    "Task b.": { reason: "no-time" },
  });
});

// A task a finished default carries says "No estimate" where it has no estimate, also where it
// waits on a task whose end is not known; one with an estimate and no planned start says no time
// is recorded for it.
test("a task a finished default carries says no estimate where it has none, and no time recorded where it has one and no planned start", () => {
  const layout = chartOf(
    planTaskRows({
      blocks: blocks({ b: 30 }),
      issue: theIssue(clock("18:30")),
      steps: steps({
        document: null,
        needs: null,
        steps: [record("default", "step", clock("17:00"), clock("17:30"), "passed")],
        task: "default",
      }),
      tasks: [task("a"), task("b", { chips: needs("a") }), task("c", { chips: needs("a") })],
    })
  );
  expect(drawing(layout)).toEqual({
    [PLAN_WORDS.legion_run]: {
      actual: [t("17:00"), t("18:30")],
      end: t("18:30"),
      reason: "no-estimate",
    },
    "Task a.": { reason: "no-estimate" },
    "Task b.": { reason: "no-time" },
    "Task c.": { reason: "no-estimate" },
  });
});

// Only an answered steps read says that nothing ran (TD6539b F1): while it stands refused, a task
// of a closed issue is ended with no time, and none says it never ran.
test("while the steps read stands refused, no task of a closed issue says it never ran", () => {
  const layout = chartOf(
    planTaskRows({
      blocks: blocks({ a: 60, b: 30 }),
      issue: theIssue(clock("18:00")),
      steps: undefined,
      tasks: [task("a"), task("b", { chips: needs("a") })],
    })
  );
  expect(drawing(layout)).toEqual({
    "Task a.": { reason: "no-time" },
    "Task b.": { reason: "no-time" },
  });
});

// TD6539 N2, as the plan owner ruled: on an issue closed at 18:00 whose plan never ran, each task
// says it never ran, at the issue's close - with Legion's `default` and no record of it, and with
// no Legion task at all. None plans, so none draws a planned bar, and none ends.
test("on a closed issue whose plan never ran, each task says it never ran, at the issue's close", () => {
  const closed: GanttReason = { closed: Date.parse(clock("18:00")), kind: "not-run" };
  for (const [read, legionRun] of [
    [steps({ document: null, needs: null, steps: [], task: "default" }), true],
    [steps(), false],
  ] as const) {
    const layout = chartOf(
      planTaskRows({
        blocks: blocks({ a: 60, b: 30 }),
        issue: theIssue(clock("18:00")),
        steps: read,
        tasks: [task("a"), task("b", { chips: needs("a") })],
      })
    );
    expect(
      layout.rows.map((line) =>
        line.kind === "row" ? [line.row.label, line.planned, line.end, line.reason] : line.kind
      )
    ).toEqual([
      ["Task a.", undefined, undefined, closed],
      ["Task b.", undefined, undefined, closed],
      ...(legionRun ? [[PLAN_WORDS.legion_run, undefined, undefined, closed]] : []),
    ]);
  }
});

// The other half of the ruling: a task whose own merge record landed and whose start never did
// says so at that end, wherever it stands - on an open issue, or on one closed later.
test("a finished task with its own end and no start says so at that end, on an open or a closed issue", () => {
  const merge = record("s", "merge", null, clock("18:00"), "passed");
  for (const closedAt of [null, clock("18:20")]) {
    const line = sThenU([merge], closedAt).rows.find(
      (one) => one.kind === "row" && one.row.label === "Task s."
    );
    expect(line?.kind === "row" ? [line.planned, line.reason] : line).toEqual([
      undefined,
      { end: Date.parse(clock("18:00")), kind: "no-start" },
    ]);
  }
});

// The plan owner's ruling on R6539b's question: a task with a record of its own did run. On an
// issue closed at 18:20, task s, whose own step record has an end and no start - it passed, or it
// stopped before its start landed - or has neither, ends at the close as a task that started
// would, and says "Ended" and the close, then that its start is not recorded. Task u, with no
// record of its own, is the one that says it never ran.
test("on a closed issue, a task with a record of its own and no start says it ended at the close, and only one with no record says it never ran", () => {
  const closedAt = clock("18:20");
  for (const own of [
    record("s", "step", null, clock("17:30"), "passed"),
    record("s", "step", null, clock("17:30"), "stopped"),
    record("s", "step", null, null, ""),
  ]) {
    expect(
      sThenU([own], closedAt).rows.map((line) =>
        line.kind === "row" ? [line.row.label, line.planned, line.reason] : line.kind
      )
    ).toEqual([
      ["Task s.", undefined, { end: Date.parse(closedAt), kind: "no-start" }],
      ["Task u.", undefined, { closed: Date.parse(closedAt), kind: "not-run" }],
    ]);
  }
});

// Spec v57 R7: a task's actual end is its merge record's end or the issue's close, never a step
// record's end. On an open issue, task s, whose own step record ended at 17:30 with no start - it
// passed, or it stopped with no task started after it - has not ended: it says no "Ended", plans
// from now as a row with no start does, and u plans after it.
test("on an open issue, a task whose own step record has an end and no start stays open and plans from now", () => {
  for (const result of ["passed", "stopped"] as const) {
    expect(drawing(sThenU([record("s", "step", null, clock("17:30"), result)]))).toEqual({
      "Task s.": { end: t("20:00"), planned: [t("19:00"), t("20:00")] },
      "Task u.": { end: t("20:30"), planned: [t("20:00"), t("20:30")] },
    });
  }
});

// R6 and R7 on a closed issue: a replacement ends the replaced `default` at its stopped record,
// before the issue's close, whether or not its start landed. Legion's run stopped at 17:30, t1
// started at 17:40, and the issue closed at 18:00. (A passed merge before the close: "one whose
// last record is a merge that passed" and "a finished task with its own end and no start…".)
test("on a closed issue, a replaced default ends at its stopped record, not at the close", () => {
  for (const started of [clock("17:00"), null]) {
    const rows = planTaskRows({
      blocks: blocks({ t1: 30 }),
      issue: theIssue(clock("18:00")),
      steps: steps(
        {
          document: null,
          needs: null,
          steps: [record("default", "step", started, clock("17:30"), "stopped")],
          task: "default",
        },
        {
          document: null,
          needs: [],
          steps: [record("t1", "step", clock("17:40"), null, "")],
          task: "t1",
        }
      ),
      tasks: [task("t1")],
    });
    expect(rows.map((row) => [row.key, row.start, row.end, row.closed])).toEqual([
      [taskId("t1"), Date.parse(clock("17:40")), Date.parse(clock("18:00")), undefined],
      [
        "default",
        started === null ? undefined : Date.parse(started),
        Date.parse(clock("17:30")),
        undefined,
      ],
    ]);
  }
});
