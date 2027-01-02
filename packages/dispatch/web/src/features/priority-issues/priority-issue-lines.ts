import type { IssueTimeline, MilestoneRead } from "@legion/contracts/dispatch-api-v2";

import {
  asksForReader,
  countedRuns,
  daysLate,
  forecasts,
  isChild,
  type MilestoneAsk,
  type MilestoneForecast,
  type MilestoneItem,
  type MilestoneMember,
  type MilestoneSign,
  milestoneForecastWords,
  milestoneItems,
  type Span,
  timelineTasks,
  waitedAsks,
  type wallClock,
} from "../issue-page/timeline/milestone-entry";

type WallClock = ReturnType<typeof wallClock>;

/** One milestone of a priority issue, as its row under the issue shows it. */
export interface MilestoneLine {
  readonly id: string;
  readonly name: string;
  readonly order: number;
  readonly sign: MilestoneSign;
  readonly done: boolean;
  readonly doneAt: number | undefined;
  /** The due day as the owner wrote it, YYYY-MM-DD. */
  readonly dueDate: string | undefined;
  /** The end of the due day in the reader's time zone. */
  readonly due: number | undefined;
  readonly expected: number | undefined;
  /** Not done, and its due day is over; without a due day, its expected day has passed. */
  readonly late: boolean;
  /**
   * Not done and not late yet, but the day its owner expects lies after its due day, or its
   * forecast says late.
   */
  readonly likelyLate: boolean;
  readonly daysLate: number;
  readonly forYou: readonly MilestoneAsk[];
  readonly asksOthers: number;
  /** Everything open it waits for: issues, milestones and those left out of the read. */
  readonly waits: number;
  /** The issues it needs that are not its own members; the work column names those. */
  readonly waitsIssues: readonly string[];
  /** The places, in the issue's order, of the open milestones it waits for. */
  readonly waitsMilestones: readonly number[];
  readonly waitsMore: number;
  readonly members: readonly MilestoneMember[];
  readonly membersMore: number;
  /** When its recorded work says it ends, "At the speed so far"; none for a done milestone. */
  readonly forecast: MilestoneForecast | undefined;
}

export interface LinesSummary {
  readonly total: number;
  readonly done: number;
  readonly late: number;
  readonly likelyLate: number;
  readonly blocked: number;
  readonly forYou: number;
  readonly next: MilestoneLine | undefined;
}

export type IssueMilestones =
  | { readonly kind: "reading" }
  | { readonly kind: "unknown" }
  | { readonly kind: "failed" }
  | { readonly kind: "read"; readonly lines: readonly MilestoneLine[] };

export const READING: IssueMilestones = { kind: "reading" };

/** A milestone whose tasks are named needs the issue's timeline to know how far they are. */
export function namesTasks(milestones: readonly MilestoneRead[]): boolean {
  return milestones.some((milestone) => milestone.tasks.length > 0);
}

const DAY_MS = 86_400_000;

function lineOf(
  item: MilestoneItem,
  now: number,
  clock: WallClock,
  reader: string | undefined,
  orders: ReadonlyMap<string, number>
): MilestoneLine {
  const { milestone, sign, standing } = item;
  const state = standing.state;
  const done = sign.kind === "done" || state.kind === "done";
  const dueDate = milestone.due_date ?? undefined;
  const due = standing.due;
  const expected = done ? undefined : item.estimate?.at;
  const overDue = !done && due !== undefined && now >= due;
  const expectedPassed = !done && due === undefined && expected !== undefined && now >= expected;
  const late = overDue || expectedPassed;
  const forecast = done ? undefined : item.forecast;
  const forecastLate = forecast !== undefined && "late" in forecast && forecast.late;
  const likelyLate =
    !done &&
    !late &&
    ((due !== undefined && expected !== undefined && expected > due) || forecastLate);
  const doneAt = state.kind === "done" ? state.at : undefined;
  const inside = new Set([
    ...(milestone.issues ?? []),
    ...(milestone.issue_details ?? []).map((member) => member.key),
  ]);
  const waitIssues = (milestone.waits_for?.issues ?? []).filter((key) => !inside.has(key));
  return {
    asksOthers: done
      ? 0
      : waitedAsks(milestone).filter((ask) => ask.state === "open" && ask.recipient !== reader)
          .length,
    daysLate: overDue
      ? Math.max(1, daysLate(now, milestone.due_date, clock))
      : expectedPassed && expected !== undefined
        ? Math.max(1, Math.ceil((now - expected) / DAY_MS))
        : state.kind === "done"
          ? state.daysLate
          : 0,
    done,
    doneAt,
    due,
    dueDate,
    expected,
    forYou: done ? [] : asksForReader(milestone, standing, reader),
    forecast,
    id: milestone.id,
    late,
    likelyLate,
    members: item.members,
    membersMore: item.membersMore,
    name: milestone.name,
    order: milestone.order,
    sign,
    waits: done ? 0 : item.waitsFor.length + item.waitsMore,
    waitsIssues: done ? [] : waitIssues,
    waitsMilestones: done
      ? []
      : (milestone.waits_for?.milestones ?? []).flatMap((id) => {
          const order = orders.get(id);
          return order === undefined ? [] : [order];
        }),
    waitsMore: done || inside.size > 0 ? 0 : item.waitsMore,
  };
}

/**
 * The lines of one issue's milestones, in their order. The state of each comes from the same
 * reckoning as the issue page's Timeline, so the words agree; the timeline read is needed only
 * where a milestone names tasks.
 */
export function milestoneLines(
  milestones: readonly MilestoneRead[],
  timeline: IssueTimeline | undefined,
  now: number,
  clock: WallClock,
  reader: string | undefined,
  milestoneForecasts: ReadonlyMap<string, MilestoneForecast> = new Map()
): readonly MilestoneLine[] {
  const items = (() => {
    if (timeline === undefined) {
      return milestoneItems(
        milestones,
        [],
        [],
        new Map<string, Span>(),
        now,
        clock,
        null,
        false,
        milestoneForecasts
      );
    }
    const ratio = timeline.estimate_ratio ?? null;
    const all = timelineTasks(timeline);
    const counted = countedRuns(timeline, all);
    const planned = forecasts(counted.tasks, now, ratio);
    const own = all.filter((task) => !isChild(task));
    return milestoneItems(
      milestones,
      counted.tasks,
      own,
      planned,
      now,
      clock,
      ratio,
      counted.leftOut,
      milestoneForecasts
    );
  })();
  const open = new Set(
    items
      .filter((item) => item.sign.kind !== "done" && item.standing.state.kind !== "done")
      .map((item) => item.milestone.id)
  );
  const orders = new Map(
    [...milestones]
      .sort((one, other) => one.order - other.order)
      .map((milestone, at) => [milestone.id, at + 1] as const)
      .filter(([id]) => open.has(id))
  );
  return items
    .map((item) => lineOf(item, now, clock, reader, orders))
    .sort(
      (one, other) =>
        one.order - other.order ||
        one.name.localeCompare(other.name) ||
        one.id.localeCompare(other.id)
    );
}

export function summaryOf(lines: readonly MilestoneLine[]): LinesSummary {
  const open = lines.filter((line) => !line.done);
  return {
    blocked: open.filter((line) => line.sign.kind === "blocked").length,
    done: lines.length - open.length,
    forYou: open.filter((line) => line.forYou.length > 0).length,
    late: open.filter((line) => line.late).length,
    likelyLate: open.filter((line) => line.likelyLate).length,
    next: open[0],
    total: lines.length,
  };
}

export const STATE_FACETS = {
  all_done: "All done",
  blocked: "Blocked",
  failed: "Could not read",
  for_you: "Waiting on you",
  late: "Late",
  likely_late: "Likely late",
  none: "No milestones",
  on_time: "Not late",
  reading: "Not read yet",
  unknown: "Milestones not known",
} as const;

export const STATE_ORDER: readonly string[] = [
  STATE_FACETS.late,
  STATE_FACETS.likely_late,
  STATE_FACETS.blocked,
  STATE_FACETS.for_you,
  STATE_FACETS.on_time,
  STATE_FACETS.all_done,
  STATE_FACETS.none,
  STATE_FACETS.unknown,
  STATE_FACETS.failed,
  STATE_FACETS.reading,
];

/** The filter values of an issue's milestones: an issue with one late and one blocked has both. */
export function stateFacets(read: IssueMilestones): string[] {
  if (read.kind !== "read") return [STATE_FACETS[read.kind]];
  const summary = summaryOf(read.lines);
  if (summary.total === 0) return [STATE_FACETS.none];
  if (summary.done === summary.total) return [STATE_FACETS.all_done];
  return [
    ...(summary.late > 0 ? [STATE_FACETS.late] : []),
    ...(summary.likelyLate > 0 ? [STATE_FACETS.likely_late] : []),
    ...(summary.late + summary.likelyLate === 0 ? [STATE_FACETS.on_time] : []),
    ...(summary.blocked > 0 ? [STATE_FACETS.blocked] : []),
    ...(summary.forYou > 0 ? [STATE_FACETS.for_you] : []),
  ];
}

/** The first filter value, the heading when the table is grouped by state. */
export function stateHeading(read: IssueMilestones): string {
  return stateFacets(read)[0] ?? STATE_FACETS.reading;
}

/** A larger number sorts first when the reader sorts by state, descending: late, then blocked. */
export function stateRisk(read: IssueMilestones): number {
  if (read.kind !== "read") return -1;
  const summary = summaryOf(read.lines);
  const open = summary.total - summary.done;
  return (
    summary.late * 100_000_000 +
    summary.likelyLate * 1_000_000 +
    summary.blocked * 10_000 +
    summary.forYou * 100 +
    open
  );
}

export interface StatePiece {
  readonly text: string;
  readonly tone?: "blocked" | "late" | "you";
}

export const PRIORITY_ISSUE_WORDS = {
  done_of: (done: number, total: number) => `${done} of ${total} done`,
  late: (count: number) => `${count} late`,
  likely_late: (count: number) => `${count} likely late`,
  blocked: (count: number) => `${count} blocked`,
  for_you: (count: number) => `${count} waiting on you`,
  waiting_on_you: "waiting on you",
  waiting_on_you_title: (title: string) => `Open the ask: ${title}`,
  none: "No milestones",
  reading: "Reading the milestones",
  unknown: "Milestones not known",
  failed: "The milestones could not be read.",
  no_next: "Nothing open",
  no_day: "No day",
  due: (day: string) => `Due ${day}`,
  late_due: (day: string, days: number) =>
    `Late ${days} ${days === 1 ? "day" : "days"}, due ${day}`,
  late_expected: (day: string, days: number) =>
    `Late ${days} ${days === 1 ? "day" : "days"}, expected ${day}`,
  due_expected: (due: string, expected: string) => `Due ${due}, expected ${expected}`,
  expected: (day: string) => `Expected ${day}`,
  done: "Done",
  done_on: (day: string, late: number) =>
    late > 0 ? `Done ${day}, ${late} ${late === 1 ? "day" : "days"} late` : `Done ${day}`,
  needs: "Needs",
  and: "and",
  and_more: (count: number) => `and ${count} more`,
  milestone_place: (place: number) => `milestone ${place}`,
  asks_others: (count: number) =>
    `${count} ${count === 1 ? "ask" : "asks"} waiting on someone else`,
  members_more: (count: number) => `and ${count} more`,
  no_members: "No issue does this yet",
  title: "Priority issues",
  /** The drag handle's tooltip: the order it sets. */
  handle_title: "Board rank",
  holder_since: (at: string) => `Has it since ${at}`,
  not_offered:
    "This Dispatch does not know milestones yet, so the list shows the issues without them.",
  empty: "No issue has the label priority.",
} as const;

/** The state of an issue's milestones in words: "2 of 5 done", then what needs a look. */
export function statePieces(read: IssueMilestones): readonly StatePiece[] {
  if (read.kind === "reading") return [{ text: PRIORITY_ISSUE_WORDS.reading }];
  if (read.kind === "unknown") return [{ text: PRIORITY_ISSUE_WORDS.unknown }];
  if (read.kind === "failed") return [{ text: PRIORITY_ISSUE_WORDS.failed }];
  const summary = summaryOf(read.lines);
  if (summary.total === 0) return [{ text: PRIORITY_ISSUE_WORDS.none }];
  return [
    { text: PRIORITY_ISSUE_WORDS.done_of(summary.done, summary.total) },
    ...(summary.late === 0
      ? []
      : [{ text: PRIORITY_ISSUE_WORDS.late(summary.late), tone: "late" as const }]),
    ...(summary.likelyLate === 0
      ? []
      : [
          {
            text: PRIORITY_ISSUE_WORDS.likely_late(summary.likelyLate),
            tone: "late" as const,
          },
        ]),
    ...(summary.blocked === 0
      ? []
      : [{ text: PRIORITY_ISSUE_WORDS.blocked(summary.blocked), tone: "blocked" as const }]),
    ...(summary.forYou === 0
      ? []
      : [{ text: PRIORITY_ISSUE_WORDS.for_you(summary.forYou), tone: "you" as const }]),
  ];
}

export interface DayWords {
  /** An instant as a day in the reader's time zone, as "Mon 5 Jan". */
  readonly at: (at: number) => string;
  /** A day as written, YYYY-MM-DD, as "Mon 5 Jan", in no time zone. */
  readonly date: (date: string) => string;
}

function dayFormat(timeZone: string, year: boolean): (at: number) => string {
  const format = new Intl.DateTimeFormat("en-GB", {
    day: "numeric",
    month: "short",
    timeZone,
    weekday: "short",
    ...(year ? { year: "numeric" } : {}),
  });
  return (at) => {
    const parts = new Map(format.formatToParts(at).map((part) => [part.type, part.value]));
    return [parts.get("weekday"), parts.get("day"), parts.get("month"), parts.get("year")]
      .filter((part) => part !== undefined)
      .join(" ");
  };
}

/** No year for this year, nor for last December; a year for any other day. */
function needsYear(year: number, month: number, thisYear: number): boolean {
  return !(year === thisYear || (year === thisYear - 1 && month === 12));
}

export function dayWords(timeZone: string, now: number): DayWords {
  const partsOf = (at: number, zone: string) => {
    const parts = new Map(
      new Intl.DateTimeFormat("en-GB", { month: "numeric", timeZone: zone, year: "numeric" })
        .formatToParts(at)
        .map((part) => [part.type, Number(part.value)])
    );
    return { month: parts.get("month") ?? 0, year: parts.get("year") ?? 0 };
  };
  const thisYear = partsOf(now, timeZone).year;
  const short = dayFormat(timeZone, false);
  const long = dayFormat(timeZone, true);
  const shortUtc = dayFormat("UTC", false);
  const longUtc = dayFormat("UTC", true);
  return {
    at: (at) => {
      const { month, year } = partsOf(at, timeZone);
      return needsYear(year, month, thisYear) ? long(at) : short(at);
    },
    date: (date) => {
      const match = /^(\d{4})-(\d{2})-(\d{2})$/u.exec(date);
      if (match === null) return date;
      const at = Date.UTC(Number(match[1]), Number(match[2]) - 1, Number(match[3]), 12);
      return needsYear(Number(match[1]), Number(match[2]), thisYear) ? longUtc(at) : shortUtc(at);
    },
  };
}

/** The day words of a line: when it was done, or whether it is late, due or expected. */
export function lineDay(line: MilestoneLine, days: DayWords): StatePiece {
  if (line.done) {
    return {
      text:
        line.doneAt === undefined
          ? PRIORITY_ISSUE_WORDS.done
          : PRIORITY_ISSUE_WORDS.done_on(days.at(line.doneAt), line.daysLate),
    };
  }
  const expected = line.expected === undefined ? undefined : days.at(line.expected);
  if (line.dueDate !== undefined) {
    const day = days.date(line.dueDate);
    if (line.late) return { text: PRIORITY_ISSUE_WORDS.late_due(day, line.daysLate), tone: "late" };
    if (expected === undefined) return { text: PRIORITY_ISSUE_WORDS.due(day) };
    return line.likelyLate
      ? { text: PRIORITY_ISSUE_WORDS.due_expected(day, expected), tone: "late" }
      : { text: PRIORITY_ISSUE_WORDS.due_expected(day, expected) };
  }
  if (expected === undefined) return { text: PRIORITY_ISSUE_WORDS.no_day };
  return line.late
    ? { text: PRIORITY_ISSUE_WORDS.late_expected(expected, line.daysLate), tone: "late" }
    : { text: PRIORITY_ISSUE_WORDS.expected(expected) };
}

/** Whether two reads of one issue's forecasts say the same, so the page keeps the one it has. */
export function sameForecasts(
  one: ReadonlyMap<string, MilestoneForecast> | undefined,
  other: ReadonlyMap<string, MilestoneForecast>
): boolean {
  if (one === undefined || one.size !== other.size) return false;
  for (const [id, forecast] of other) {
    const was = one.get(id);
    if (was === undefined) return false;
    if ("missing" in forecast || "missing" in was) {
      if (!("missing" in forecast && "missing" in was && forecast.missing === was.missing))
        return false;
    } else if (
      forecast.at !== was.at ||
      forecast.late !== was.late ||
      forecast.sooner !== was.sooner
    ) {
      return false;
    }
  }
  return true;
}

/**
 * The forecast words of a line, red when the forecast says late. None for a done line, nor for a
 * milestone that has no forecast: the table shows no reason, the issue page does.
 */
export function forecastPiece(line: MilestoneLine): StatePiece | undefined {
  const forecast = line.forecast;
  if (forecast === undefined || "missing" in forecast) return undefined;
  const text = milestoneForecastWords(forecast);
  if (text === undefined) return undefined;
  return forecast.late ? { text, tone: "late" } : { text };
}

/** The moment that sorts an issue by its next milestone: its due day, else its expected day. */
export function nextAt(read: IssueMilestones): number {
  if (read.kind !== "read") return Number.POSITIVE_INFINITY;
  const next = summaryOf(read.lines).next;
  return next?.due ?? next?.expected ?? Number.POSITIVE_INFINITY;
}
