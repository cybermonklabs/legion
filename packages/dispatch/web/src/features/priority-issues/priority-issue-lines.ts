import type { IssueTimeline, MilestoneRead } from "@legion/contracts/dispatch-api-v2";

import { isNotOfferedYet } from "../../api/client";
import { type MilestoneWaitLabel, openMilestoneWaitLabels } from "../issue-page/milestone-waits";
import type { wallClock } from "../issue-page/plan-filter/gantt-time";
import {
  asksForReader,
  type MilestoneAsk,
  waitedAsks,
} from "../issue-page/timeline/milestone-asks";
import type { MilestoneForecast } from "../issue-page/timeline/milestone-forecast";
import {
  datePieces,
  type MilestoneDays,
  type MilestonePiece,
} from "../issue-page/timeline/milestone-pieces";
import type { MilestoneSign } from "../issue-page/timeline/milestone-sign";
import {
  countedRuns,
  forecasts,
  instant,
  isChild,
  type Span,
  timelineTasks,
} from "../issue-page/timeline/timeline-arithmetic";
import {
  type MilestoneItem,
  type MilestoneMember,
  milestoneItems,
  milestoneLateness,
} from "../issue-page/timeline/timeline-milestone-rows";

type WallClock = ReturnType<typeof wallClock>;

export interface MilestoneLine {
  readonly id: string;
  readonly name: string;
  readonly order: number;
  readonly sign: MilestoneSign;
  readonly done: boolean;
  readonly doneAt: number | undefined;
  readonly dueDate: string | undefined;
  readonly due: number | undefined;
  readonly expected: number | undefined;
  readonly late: boolean;
  readonly likelyLate: boolean;
  readonly day: readonly StatePiece[];
  readonly forYou: readonly MilestoneAsk[];
  readonly asksOthers: number;
  readonly waits: number;
  readonly waitsForOtherMilestones: readonly MilestoneWaitLabel[];
  readonly waitsIssues: readonly string[];
  readonly waitsMilestones: readonly number[];
  readonly waitsMore: number;
  readonly waitsMoreMilestones: number;
  readonly members: readonly MilestoneMember[];
  readonly membersMore: number;
  readonly forecast: StatePiece | undefined;
  readonly forecastIncomplete?: true;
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

export function issueMilestonesOf(
  milestones: { data?: MilestoneRead[]; error: unknown; isError: boolean } | undefined,
  timeline: { data?: IssueTimeline; isError: boolean; isPending: boolean } | undefined,
  at: {
    readonly clock: WallClock;
    readonly closedAt: string | null | undefined;
    readonly day: (at: number) => string;
    readonly now: number;
    readonly reader: string | undefined;
  },
  forecast?: ReadonlyMap<string, MilestoneForecast>
): IssueMilestones {
  const { clock, closedAt, day, reader } = at;
  const now = instant(closedAt ?? null) ?? at.now;
  if (milestones === undefined) return READING;
  if (milestones.isError) {
    return isNotOfferedYet(milestones.error) ? { kind: "unknown" } : { kind: "failed" };
  }
  const read = milestones.data;
  if (read === undefined || timeline?.isPending === true) return READING;
  if (timeline?.isError === true) return { kind: "failed" };
  return {
    kind: "read",
    lines: milestoneLines(read, timeline?.data, now, clock, reader, day, forecast),
  };
}

export function namesTasks(milestones: readonly MilestoneRead[]): boolean {
  return milestones.some((milestone) => milestone.tasks.length > 0);
}

function dayPiece(piece: MilestonePiece): StatePiece {
  const text = piece.text;
  if (piece.tone === "failed") return { text, tone: "late" };
  if (piece.forecast === "missing") return { text, tone: "quiet" };
  return { text };
}

function lineOf(
  item: MilestoneItem,
  frame: MilestoneDays,
  reader: string | undefined,
  orders: ReadonlyMap<string, number>
): MilestoneLine {
  const { milestone, sign, standing } = item;
  const state = standing.state;
  const done = sign.kind === "done" || state.kind === "done";
  const dueDate = milestone.due_date ?? undefined;
  const due = standing.due;
  const expected = done ? undefined : item.estimate?.at;
  const doneAt = state.kind === "done" ? state.at : undefined;
  const inside = new Set([
    ...(milestone.issues ?? []),
    ...(milestone.issue_details ?? []).map((member) => member.key),
  ]);
  const waitIssues = (milestone.waits_for?.issues ?? []).filter((key) => !inside.has(key));
  const waitsMilestones = done
    ? []
    : (milestone.waits_for?.milestones ?? []).flatMap((id) => {
        const order = orders.get(id);
        return order === undefined ? [] : [order];
      });
  const omittedIssues =
    inside.size > 0 && (waitIssues.length > 0 || waitsMilestones.length > 0) ? 0 : item.waitsMore;
  const waitsForOtherMilestones = done
    ? []
    : openMilestoneWaitLabels(milestone.waits_for).filter((label) => label.issueKey !== undefined);
  const omittedMilestones = done ? 0 : (milestone.waits_for?.omitted_milestones ?? 0);
  const lateness = milestoneLateness(item, frame.now);
  const dates = datePieces(item, frame);
  const forecast = dates.find((piece) => piece.forecast !== undefined);
  return {
    asksOthers: done
      ? 0
      : waitedAsks(milestone).filter((ask) => ask.state === "open" && ask.recipient !== reader)
          .length,
    day: dates.filter((piece) => piece.forecast === undefined).map(dayPiece),
    done,
    doneAt,
    due,
    dueDate,
    expected,
    forYou: done ? [] : asksForReader(milestone, standing, reader),
    forecast: forecast === undefined ? undefined : dayPiece(forecast),
    ...(forecast !== undefined &&
    item.forecast !== undefined &&
    "at" in item.forecast &&
    item.forecast.incomplete !== undefined
      ? { forecastIncomplete: true as const }
      : {}),
    id: milestone.id,
    late: lateness === "late",
    likelyLate: lateness === "likely_late",
    members: item.members,
    membersMore: item.membersMore,
    name: milestone.name,
    order: milestone.order,
    sign,
    waits: done
      ? 0
      : item.waitsForMilestones.length +
        item.waitsForIssues.length +
        item.waitsMore +
        waitsForOtherMilestones.length +
        omittedMilestones,
    waitsForOtherMilestones,
    waitsIssues: done ? [] : waitIssues,
    waitsMilestones,
    waitsMore: done ? 0 : omittedIssues + omittedMilestones,
    waitsMoreMilestones: omittedMilestones,
  };
}

export function milestoneLines(
  milestones: readonly MilestoneRead[],
  timeline: IssueTimeline | undefined,
  now: number,
  clock: WallClock,
  reader: string | undefined,
  day: (at: number) => string,
  forecast?: ReadonlyMap<string, MilestoneForecast>
): readonly MilestoneLine[] {
  const frame: MilestoneDays = {
    day,
    now,
    sameDay: (one, other) => {
      const first = clock.read(one);
      const second = clock.read(other);
      return first.year === second.year && first.month === second.month && first.day === second.day;
    },
  };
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
        forecast
      );
    }
    const ratio = timeline.estimate_ratio ?? null;
    const all = timelineTasks(timeline);
    const counted = countedRuns(timeline, all);
    const planned =
      timeline.closed_at == null ? forecasts(counted.tasks, now, ratio) : new Map<string, Span>();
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
      forecast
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
    .map((item) => lineOf(item, frame, reader, orders))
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
  incomplete: "Forecast incomplete",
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
  STATE_FACETS.incomplete,
  STATE_FACETS.on_time,
  STATE_FACETS.all_done,
  STATE_FACETS.none,
  STATE_FACETS.unknown,
  STATE_FACETS.failed,
  STATE_FACETS.reading,
];

export function stateFacets(read: IssueMilestones): string[] {
  if (read.kind !== "read") return [STATE_FACETS[read.kind]];
  const summary = summaryOf(read.lines);
  if (summary.total === 0) return [STATE_FACETS.none];
  if (summary.done === summary.total) return [STATE_FACETS.all_done];
  return [
    ...(summary.late > 0 ? [STATE_FACETS.late] : []),
    ...(summary.likelyLate > 0 ? [STATE_FACETS.likely_late] : []),
    ...(summary.late === 0 && summary.likelyLate === 0
      ? [
          read.lines.some((line) => line.forecastIncomplete)
            ? STATE_FACETS.incomplete
            : STATE_FACETS.on_time,
        ]
      : []),
    ...(summary.blocked > 0 ? [STATE_FACETS.blocked] : []),
    ...(summary.forYou > 0 ? [STATE_FACETS.for_you] : []),
  ];
}

export function stateHeading(read: IssueMilestones): string {
  return stateFacets(read)[0] ?? STATE_FACETS.reading;
}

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
  readonly tone?: "blocked" | "late" | "quiet" | "you";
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
  needs: "Needs",
  and: "and",
  and_more: (count: number) => `and ${count} more`,
  milestone_place: (place: number) => `milestone ${place}`,
  asks_others: (count: number) =>
    `${count} ${count === 1 ? "ask" : "asks"} waiting on someone else`,
  members_more: (count: number) => `and ${count} more`,
  no_members: "No issue does this yet",
  title: "Priority issues",
  handle_title: "Board rank",
  holder_since: (at: string) => `Has it since ${at}`,
  not_offered:
    "This Dispatch does not know milestones yet, so the list shows the issues without them.",
  empty: "No issue has the label priority.",
  first_of: (shown: number, total: number) =>
    `First ${shown.toLocaleString("en-GB")} of ${total.toLocaleString("en-GB")} priority issues`,
} as const;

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
      : [{ text: PRIORITY_ISSUE_WORDS.likely_late(summary.likelyLate), tone: "late" as const }]),
    ...(summary.blocked === 0
      ? []
      : [{ text: PRIORITY_ISSUE_WORDS.blocked(summary.blocked), tone: "blocked" as const }]),
    ...(summary.forYou === 0
      ? []
      : [{ text: PRIORITY_ISSUE_WORDS.for_you(summary.forYou), tone: "you" as const }]),
  ];
}

export interface DayWords {
  readonly at: (at: number) => string;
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
      forecast.sooner !== was.sooner ||
      forecast.incomplete?.undated !== was.incomplete?.undated ||
      forecast.incomplete?.tasks !== was.incomplete?.tasks ||
      forecast.incomplete?.childIssues !== was.incomplete?.childIssues ||
      forecast.incomplete?.dependencies?.join("\n") !== was.incomplete?.dependencies?.join("\n")
    ) {
      return false;
    }
  }
  return true;
}

export function nextAt(read: IssueMilestones): number {
  if (read.kind !== "read") return Number.POSITIVE_INFINITY;
  const next = summaryOf(read.lines).next;
  return next?.due ?? next?.expected ?? Number.POSITIVE_INFINITY;
}
