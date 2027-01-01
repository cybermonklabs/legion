import { expect, test } from "bun:test";

import type { ArtifactBlock, BlockAttributeValue, IssueDetails } from "../../../api/types";
import { artifact, issueDetails, node } from "../decisions-filter/decisions-fixtures";
import type { NodeChip, TreeNode } from "../issue-tree";
import { BLOCK_ATTRIBUTE_LABELS } from "../page-words";
import { blockNodeId } from "../statement-rules";
import { estimateMinutes, estimateWords, planTaskRows } from "./gantt-rows";
import { axisOf, dayEnd, type GanttAxis, wallClock } from "./gantt-time";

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

/** The issue's read: its spec and its plan, the plan named as its plan document. */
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

interface Span {
  readonly from: number;
  readonly to: number;
}

interface Case {
  readonly ahead?: number;
  readonly due?: string;
  readonly now?: number;
  readonly ticks?: number;
  readonly timeZone?: string;
}

function chartOf(
  shapes: readonly Span[],
  { ahead, due, now = NOW, ticks = 12, timeZone = ZONE }: Case = {}
): { readonly axis: GanttAxis; readonly due: number | undefined; readonly now: number } {
  const wall = wallClock(timeZone);
  const end = due === undefined ? undefined : dayEnd(due, wall);
  const drawn = ahead === undefined ? shapes : [...shapes, { from: now, to: now + ahead * MINUTE }];
  const marks = end === undefined ? [now] : [now, end];
  const from = Math.min(...marks, ...drawn.map((shape) => shape.from));
  const to = Math.max(from + HOUR, ...marks, ...drawn.map((shape) => shape.to));
  return { axis: axisOf(from, to, ticks, wall), due: end, now };
}

const TWO_YEARS: readonly Span[] = [
  { from: Date.parse("2025-01-01T12:00:00Z"), to: Date.parse(clock("18:00")) },
];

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

// The server stores sizes of 0 and above 10,000 minutes, up to the largest safe integer, which the
// chart draws as no estimate.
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

/** Each tick as its instant and whether it starts a day. */
function ticksOf(layout: { readonly axis: GanttAxis }): string[] {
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
function expectSmallestFourWeeks(
  layout: { readonly axis: GanttAxis },
  most: number,
  zone: string
): void {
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
  const hours = chartOf([], {
    ahead: 60,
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
  const days = chartOf([], {
    ahead: 60,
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
  const layout = chartOf([], {
    ahead: 60,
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
  const layout = chartOf([], { ahead: 60, due: "2027-01-03" });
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

// R4: where no fixed step fits, the ticks stand the smallest whole multiple of 28 days apart
// that does. The 691 days from 2025-01-02 to 2026-11-24 take 25 ticks 28 days apart, 13 ticks
// 56 days apart and 9 ticks 84 days apart.
test("a span of two years has ticks 84 days apart, the smallest whole multiple of 28 days that puts at most 12 on it", () => {
  const layout = chartOf(TWO_YEARS);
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
  for (const [due, end] of [
    ["9999-12-31", "+010000-01-01T00:00:00.000Z"],
    ["0001-01-01", "0001-01-02T00:00:00.000Z"],
    ["0099-12-31", "0100-01-01T00:00:00.000Z"],
  ] as const) {
    const where = `with the due date ${due}`;
    const layout = chartOf([], { ahead: 60, due, timeZone: "UTC" });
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
    const none = chartOf([], { ahead: 60, due, ticks: 0, timeZone: "UTC" });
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
  for (let most = 1; most <= 12; most += 1) {
    expectSmallestFourWeeks(
      chartOf([], { ahead: 60, due: "9999-12-31", ticks: most, timeZone: "UTC" }),
      most,
      "UTC"
    );
    expectSmallestFourWeeks(chartOf(TWO_YEARS, { ticks: most }), most, ZONE);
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
  for (const [zone, options] of [
    [ZONE, { ahead: 60, due: "2026-11-25", now: Date.parse("2026-11-25T02:00:00Z") }],
    ["UTC", { ahead: 30 * 60 }],
  ] as const) {
    const allowed = chartOf([], { ...options, timeZone: zone });
    const none = chartOf([], { ...options, ticks: 0, timeZone: zone });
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
  const layout = chartOf([], {
    ahead: 720,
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
  const layout = chartOf([{ from, to }], {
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
      [{ from: Date.parse(from), to: Date.parse(to) }],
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
      [{ from: Date.parse(from), to: Date.parse(to) }],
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
    [{ from: start - 2 * HOUR, to: start + 2 * HOUR }],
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
