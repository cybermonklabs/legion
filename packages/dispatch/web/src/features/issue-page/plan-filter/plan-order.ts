import type { Artifact } from "../../../api/types";
import { parseNodeReference } from "../../refs/routes";
import { documentOfNode } from "../issue-artifacts";
import type { NodeChip, TreeNode } from "../issue-tree";
import { BLOCK_ATTRIBUTE_LABELS } from "../page-words";
import { blockNodeId } from "../statement-rules";

/**
 * The Gantt chart's one order and one layout, over rows of its own type.
 *
 * The order keeps the Plan view's walk: begin with each row nothing depends on, in the order
 * handed over, place its dependencies in that same order, then place the row. A chain stays
 * together. Rows that depend on each other form one cycle, drawn as one line with no bar.
 *
 * The layout works out each row's times from its dependencies, whatever the order of the
 * entries. A cycle's members plan from their dependencies outside the cycle. Missing keys
 * give no edge. The axis spans the drawn shapes, now and the end of the due day in the reader's
 * time zone. Both functions are pure: no React, reads or clock.
 */

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/** A chart row. Estimates are whole minutes; times are epoch milliseconds. */
export interface GanttRow {
  readonly key: string;
  readonly label: string;
  readonly estimate?: number;
  readonly start?: number;
  readonly end?: number;
  /** The keys of the rows this row is blocked by. */
  readonly dependsOn: readonly string[];
  /** The start to plan from when blocked by nothing; now when absent. */
  readonly plansFrom?: number;
  /** No longer open, even without an actual end. */
  readonly ended?: boolean;
}

export interface GanttCycle {
  readonly kind: "cycle";
  readonly rows: readonly GanttRow[];
}

export type GanttEntry = GanttCycle | { readonly kind: "row"; readonly row: GanttRow };

/** The document part of a block node's id, `<slug>#b-<block id>` (`statement-rules.ts`'s
 *  `blockNodeId`), and `""` for a node that is no block of a document. */
function documentOf(id: string): string {
  const at = id.lastIndexOf("#b-");
  return at === -1 ? "" : id.slice(0, at);
}

/** One chip's needs target, shared by the adapter and the view's chip lookup. */
export function neededId(task: TreeNode, chip: NodeChip): string | undefined {
  if (task.type !== "plan_task" || chip.label !== BLOCK_ATTRIBUTE_LABELS.needs) return undefined;
  const route = parseNodeReference(chip.ref);
  const block = route !== undefined && "block" in route ? route.block : undefined;
  return block === undefined ? undefined : blockNodeId(documentOf(task.id), block.id);
}

/**
 * The documents the plan's tasks are blocks of (`issue-artifacts.ts`'s `documentOfNode`, which
 * reads a block node's id against the issue's artifacts by slug), each once, in the order of its
 * first task in `tasks`: the documents whose block lists give the plan's own order
 * (`writtenOrder`). A node that is no block of a document the issue holds names none.
 */
export function taskDocumentIds(
  tasks: readonly TreeNode[],
  artifacts: ReadonlyMap<string, Artifact>
): readonly string[] {
  return [
    ...new Set(
      tasks.flatMap((task) => {
        const held = documentOfNode(task.id, artifacts);
        return held === undefined ? [] : [held.artifact.id];
      })
    ),
  ];
}

/**
 * `tasks` in the order the plan is written in, which is the plan's own order: the order
 * `planOrder` follows wherever the `needs` leave it a choice. The Plan filter's view hands the
 * tasks over grouped by the statement each one serves, which is the spec's order and not the
 * plan's, so the view hands them to `planOrder` through this.
 *
 * `written` holds the block ids of each document the tasks are blocks of, by the document's id,
 * in the order the document writes them, as the page's blocks read holds them (`useIssueTree.ts`
 * reads them under the same key, so the view sends no request of its own). The documents stand
 * in the map's own order, and a document whose read has not answered is not in it: a task the
 * page holds no place for - its document unread or not the issue's, its block not in the list -
 * keeps the place `tasks` gives it, after the rest.
 */
export function writtenOrder(
  tasks: readonly TreeNode[],
  artifacts: ReadonlyMap<string, Artifact>,
  written: ReadonlyMap<string, readonly string[]>
): readonly TreeNode[] {
  const places = new Map<string, number>();
  let place = 0;
  for (const [id, blocks] of written) {
    for (const block of blocks) {
      places.set(`${id} ${block}`, place);
      place += 1;
    }
  }
  const placeOf = (task: TreeNode): number => {
    const held = documentOfNode(task.id, artifacts);
    const at = held === undefined ? undefined : places.get(`${held.artifact.id} ${held.blockId}`);
    return at ?? Number.POSITIVE_INFINITY;
  };
  return tasks
    .map((task, index) => ({ index, place: placeOf(task), task }))
    .sort((one, other) =>
      one.place === other.place ? one.index - other.index : one.place - other.place
    )
    .map((held) => held.task);
}

/** Rows in the chart's order, each once at its first place. A dependency on a key no row has
 *  gives no edge. */
export function planOrder(drawn: readonly GanttRow[]): readonly GanttEntry[] {
  const seen = new Set<string>();
  const nodes = drawn.filter((node) => {
    if (seen.has(node.key)) return false;
    seen.add(node.key);
    return true;
  });
  const at = new Map(nodes.map((node, index) => [node.key, index]));
  // What each node needs, by index. A need naming a task this plan does not hold is no edge,
  // and puts the task under no order.
  const needs = nodes.map((node) =>
    node.dependsOn.flatMap((key) => {
      const index = at.get(key);
      return index === undefined ? [] : [index];
    })
  );
  // Every task each task needs, through the rest as well as directly, which is what tells a
  // cycle from a chain: a task is in a cycle with every task it needs that needs it back.
  const reaches = nodes.map((_node, from) => {
    const found = new Set<number>();
    const walking = [...(needs[from] ?? [])];
    while (walking.length > 0) {
      const next = walking.pop();
      if (next === undefined || found.has(next)) continue;
      found.add(next);
      walking.push(...(needs[next] ?? []));
    }
    return found;
  });
  // The group each task is in, named by the earliest task in it: a task on its own, or every
  // task of one cycle, which all answer to the same name because needing each other both ways
  // holds between every pair of them.
  const groupOf = nodes.map((_node, index) => {
    let earliest = index;
    for (const other of reaches[index] ?? []) {
      if (other < earliest && reaches[other]?.has(index) === true) earliest = other;
    }
    return earliest;
  });
  const members = new Map<number, number[]>();
  groupOf.forEach((group, index) => {
    const held = members.get(group);
    if (held === undefined) members.set(group, [index]);
    else held.push(index);
  });
  // Which groups each group waits on, and every group some other group waits on. An edge inside
  // one group is no wait: that is what being one group means.
  const waitsOn = new Map<number, Set<number>>();
  const waitedOn = new Set<number>();
  needs.forEach((needed, index) => {
    const group = groupOf[index] ?? index;
    for (const one of needed) {
      const before = groupOf[one] ?? one;
      if (before === group) continue;
      const waiting = waitsOn.get(group) ?? new Set<number>();
      waiting.add(before);
      waitsOn.set(group, waiting);
      waitedOn.add(before);
    }
  });
  // The order is a depth-first walk that places the groups a group needs, each the same way,
  // before the group itself, so a need stands above the first group that needs it, past only
  // that group's other needs, and a chain reads down the page. It starts from each group no other
  // group needs, in the plan's own order, and takes the groups one needs in that order too. A
  // group placed already keeps its place. Every group is reached from a start, since groups never
  // wait on each other in a circle: the tasks of such a circle would be one group.
  const entries: GanttEntry[] = [];
  const placed = new Set<number>();
  const place = (group: number): void => {
    if (placed.has(group)) return;
    placed.add(group);
    for (const before of [...(waitsOn.get(group) ?? [])].sort((one, other) => one - other)) {
      place(before);
    }
    const rows = (members.get(group) ?? []).flatMap((index) => {
      const node = nodes[index];
      return node === undefined ? [] : [node];
    });
    const alone = rows.length === 1 && (needs[group] ?? []).every((one) => one !== group);
    const first = rows[0];
    if (alone && first !== undefined) entries.push({ kind: "row", row: first });
    else entries.push({ kind: "cycle", rows });
  };
  for (const group of [...members.keys()].sort((one, other) => one - other)) {
    if (!waitedOn.has(group)) place(group);
  }
  return entries;
}
/** One shape on the time axis. */
export interface GanttSpan {
  readonly from: number;
  readonly to: number;
}

/** Why a row draws no planned bar: an unknown dependency end, else no estimate. */
export type GanttReason =
  | { readonly kind: "waits"; readonly key: string }
  | { readonly kind: "no-estimate" };

export interface GanttBars {
  readonly kind: "row";
  readonly row: GanttRow;
  readonly actual?: GanttSpan;
  readonly planned?: GanttSpan;
  readonly overrun?: GanttSpan;
  readonly end?: number;
  readonly reason?: GanttReason;
}

export type GanttLine = GanttBars | GanttCycle;

export interface GanttArrow {
  readonly from: string;
  readonly fromAt: number;
  readonly to: string;
  readonly toAt: number;
  readonly warning: boolean;
}

export interface GanttTick {
  readonly at: number;
  /** The first instant of a local day: the label names the date instead of the hour. */
  readonly day: boolean;
}

export interface GanttAxis {
  readonly from: number;
  readonly step: number;
  readonly ticks: readonly GanttTick[];
  readonly to: number;
}

export interface GanttLayout {
  readonly arrows: readonly GanttArrow[];
  readonly axis: GanttAxis;
  readonly due?: number;
  readonly now: number;
  readonly rows: readonly GanttLine[];
}

export interface GanttOptions {
  readonly due?: string | undefined;
  readonly now: number;
  readonly ticks: number;
  readonly timeZone: string;
}

interface RowTimes {
  readonly end?: number;
  readonly open: boolean;
  readonly plannedEnd?: number;
  readonly start?: number;
}

/** The latest end when all are known; minus infinity when there are none. */
function latest(ends: readonly (number | undefined)[]): number | undefined {
  let found = Number.NEGATIVE_INFINITY;
  for (const end of ends) {
    if (end === undefined) return undefined;
    found = Math.max(found, end);
  }
  return found;
}

/** The chart's shapes, arrows and local-time axis, at the caller's clock. */
export function planChart(entries: readonly GanttEntry[], options: GanttOptions): GanttLayout {
  const { now } = options;
  const all = entries.flatMap((entry) => (entry.kind === "row" ? [entry.row] : entry.rows));
  const rowOf = new Map<string, GanttRow>();
  for (const row of all) if (!rowOf.has(row.key)) rowOf.set(row.key, row);
  const drawnAt = new Map([...rowOf.keys()].map((key, index) => [key, index]));
  const cycleOf = new Map<string, number>();
  entries.forEach((entry, index) => {
    if (entry.kind === "cycle") for (const row of entry.rows) cycleOf.set(row.key, index);
  });
  // A missing row, the row itself or a member of its own cycle gives no dependency here.
  const dependenciesOf = (row: GanttRow): readonly string[] => {
    const cycle = cycleOf.get(row.key);
    return row.dependsOn.filter(
      (key) =>
        key !== row.key && rowOf.has(key) && (cycle === undefined || cycleOf.get(key) !== cycle)
    );
  };
  // Work out each row once, recursively, so entry order changes no time.
  const times = new Map<string, RowTimes>();
  const walking = new Set<string>();
  const timesOf = (row: GanttRow): RowTimes => {
    const held = times.get(row.key);
    if (held !== undefined) return held;
    walking.add(row.key);
    const blockers = dependenciesOf(row).flatMap((key) => {
      const other = rowOf.get(key);
      return other === undefined || walking.has(other.key) ? [] : [timesOf(other).end];
    });
    const start = row.start ?? (blockers.length === 0 ? (row.plansFrom ?? now) : latest(blockers));
    const open = row.end === undefined && row.ended !== true;
    const plannedEnd =
      start === undefined || row.estimate === undefined ? undefined : start + row.estimate * MINUTE;
    // The actual end, else the planned end, held at now while the row is open.
    let end = row.end;
    if (end === undefined && plannedEnd !== undefined) {
      end = open ? Math.max(plannedEnd, now) : plannedEnd;
    }
    walking.delete(row.key);
    const found: RowTimes = {
      ...(end === undefined ? {} : { end }),
      open,
      ...(plannedEnd === undefined ? {} : { plannedEnd }),
      ...(start === undefined ? {} : { start }),
    };
    times.set(row.key, found);
    return found;
  };
  const lines = entries.map((entry): GanttLine => {
    if (entry.kind === "cycle") return entry;
    const { row } = entry;
    const { end, open, plannedEnd, start } = timesOf(row);
    const planned =
      start === undefined || plannedEnd === undefined || end === undefined
        ? undefined
        : { from: start, to: plannedEnd };
    let reason: GanttReason | undefined;
    if (planned === undefined) {
      const waitsOn =
        start === undefined
          ? dependenciesOf(row)
              .filter((key) => {
                const other = rowOf.get(key);
                return other !== undefined && timesOf(other).end === undefined;
              })
              .sort(
                (one, other) =>
                  (drawnAt.get(one) ?? Number.POSITIVE_INFINITY) -
                  (drawnAt.get(other) ?? Number.POSITIVE_INFINITY)
              )[0]
          : undefined;
      reason = waitsOn === undefined ? { kind: "no-estimate" } : { key: waitsOn, kind: "waits" };
    }
    return {
      kind: "row",
      row,
      ...(row.start === undefined ? {} : { actual: { from: row.start, to: row.end ?? now } }),
      ...(planned === undefined ? {} : { planned }),
      ...(planned === undefined || !open || now <= planned.to
        ? {}
        : { overrun: { from: planned.to, to: now } }),
      ...(end === undefined ? {} : { end }),
      ...(reason === undefined ? {} : { reason }),
    };
  });
  const barsOf = new Map(
    lines.flatMap((line) => (line.kind === "row" ? [[line.row.key, line] as const] : []))
  );
  const shapesOf = (bars: GanttBars): readonly GanttSpan[] =>
    [bars.actual, bars.planned, bars.overrun].flatMap((shape) =>
      shape === undefined ? [] : [shape]
    );
  // An arrow needs a drawn shape at each end: it runs from the end of the row depended on to the
  // dependent's actual start, else its planned start. Warning colours reflect actual times alone.
  const arrows = lines.flatMap((line): GanttArrow[] => {
    if (line.kind === "cycle") return [];
    const { row } = line;
    const dependent = timesOf(row);
    return dependenciesOf(row).flatMap((key): GanttArrow[] => {
      const before = barsOf.get(key);
      const fromAt = before?.end;
      if (before === undefined || fromAt === undefined) return [];
      if (!shapesOf(before).some((shape) => shape.to === fromAt)) return [];
      const toAt = row.start ?? dependent.start;
      if (toAt === undefined || !shapesOf(line).some((shape) => shape.from === toAt)) return [];
      const ended = before.row.end;
      const warning = row.start !== undefined && (ended === undefined || ended > row.start);
      return [{ from: key, fromAt, to: row.key, toAt, warning }];
    });
  });
  const clock = wallClock(options.timeZone);
  const due = options.due === undefined ? undefined : dayEnd(options.due, clock);
  const drawn = [...barsOf.values()].flatMap(shapesOf);
  const marks = due === undefined ? [now] : [now, due];
  const from = Math.min(...marks, ...drawn.map((shape) => shape.from));
  const to = Math.max(from + HOUR, ...marks, ...drawn.map((shape) => shape.to));
  return {
    arrows,
    axis: axisOf(from, to, options.ticks, clock),
    ...(due === undefined ? {} : { due }),
    now,
    rows: lines,
  };
}

interface WallTime {
  readonly day: number;
  readonly hour: number;
  readonly minute: number;
  readonly month: number;
  readonly second: number;
  readonly year: number;
}

/** A local date, its day possibly past the end of its month, which carries on into the next. */
type WallDate = Pick<WallTime, "day" | "month" | "year">;

interface WallClock {
  /** The earliest instant whose local date is that date or later: its first midnight, or where
   *  the clock jumps over midnight, the instant the jump ends. */
  readonly dayStart: (year: number, month: number, day: number) => number;
  readonly read: (at: number) => WallTime;
}

/** The Gregorian calendar repeats every 400 years, which are 146,097 days. */
const GREGORIAN_CYCLE = 146_097 * DAY;

/** A wall time read as UTC, in epoch milliseconds, for every year the chart reads, 1 to 10000.
 *  `Date.UTC` reads a year from 0 to 99 as 1900 to 1999, so this reads the same wall time one
 *  cycle of the calendar later and takes the cycle off again. A day or a month past the end of
 *  its month or year carries on into the next, as in `Date.UTC`. */
function utcOf(
  year: number,
  month: number,
  day: number,
  hour: number,
  minute = 0,
  second = 0
): number {
  return Date.UTC(year + 400, month - 1, day, hour, minute, second) - GREGORIAN_CYCLE;
}

/** Further from UTC than any offset the zone data holds, about 16 hours at most. */
const REACH = 17 * HOUR;
/** Offsets are sampled this far apart, and each change between two samples is found by halving. */
const SAMPLE = 6 * HOUR;

function wallClock(timeZone: string): WallClock {
  const format = new Intl.DateTimeFormat("en-US", {
    day: "numeric",
    era: "short",
    hour: "numeric",
    hourCycle: "h23",
    minute: "numeric",
    month: "numeric",
    second: "numeric",
    timeZone,
    year: "numeric",
  });
  const read = (at: number): WallTime => {
    const parts = format.formatToParts(at);
    const part = (type: Intl.DateTimeFormatPartTypes): number =>
      Number(parts.find((one) => one.type === type)?.value ?? Number.NaN);
    // Without its era, a year before year 1 reads as its year of that era: 1 BC as 1.
    const bc = parts.find((one) => one.type === "era")?.value === "BC";
    return {
      day: part("day"),
      hour: part("hour"),
      minute: part("minute"),
      month: part("month"),
      second: part("second"),
      year: bc ? 1 - part("year") : part("year"),
    };
  };
  const offsetAt = (at: number): number => {
    const wall = read(at);
    const whole = Math.floor(at / 1000) * 1000;
    return utcOf(wall.year, wall.month, wall.day, wall.hour, wall.minute, wall.second) - whole;
  };
  /** The first whole second after `lo`, up to `hi`, whose offset differs from `lo`'s. */
  const changeIn = (lo: number, hi: number): number => {
    const offset = offsetAt(lo);
    let same = Math.floor(lo / 1000);
    let other = Math.floor(hi / 1000);
    while (other - same > 1) {
      const middle = Math.floor((same + other) / 2);
      if (offsetAt(middle * 1000) === offset) same = middle;
      else other = middle;
    }
    return other * 1000;
  };
  // A day starts at the earliest instant whose local date is that day or later. Around its
  // midnight read as UTC, the offset changes only where the clock does, so the instants there fall
  // into stretches of one offset each, and in a stretch of offset `o` the local date reaches the day
  // at `wall - o`. The day starts in the first stretch that reaches it, at the later of the
  // stretch's start and `wall - o`: a local midnight, the end of a jump over midnight, or the first
  // of two midnights where the clock goes back over one.
  const dayStart = (year: number, month: number, day: number): number => {
    const wall = utcOf(year, month, day, 0);
    const starts = [wall - REACH];
    for (let lo = wall - REACH; lo < wall + REACH; lo += SAMPLE) {
      let from = lo;
      while (offsetAt(from) !== offsetAt(lo + SAMPLE)) {
        from = changeIn(from, lo + SAMPLE);
        starts.push(from);
      }
    }
    let at = Number.NaN;
    for (const [index, start] of starts.entries()) {
      at = Math.max(start, wall - offsetAt(start));
      if (at < (starts[index + 1] ?? Number.POSITIVE_INFINITY)) break;
    }
    return at;
  };
  return { dayStart, read };
}

/** A due day ends where the following local day starts. */
function dayEnd(date: string, clock: WallClock): number | undefined {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/u.exec(date);
  if (match === null) return undefined;
  return clock.dayStart(Number(match[1]), Number(match[2]), Number(match[3]) + 1);
}

const HOUR_STEPS = [1, 3, 6, 12];
const DAY_STEPS = [1, 7];
/** The coarsest step of days R4 names, and the unit of each coarser step. */
const FOUR_WEEKS = 28;

/** Whole steps from local midnight, including a clock change, and the start of each day, which is
 *  a tick of its own where the clock skips midnight. Each candidate is the first local whole hour
 *  at or after one hour past the last: a change of part of an hour, such as Lord Howe's 30
 *  minutes, leaves every later step of one hour off the whole hour, so each step realigns to the
 *  local clock rather than keeping the offset it started with. A day start on a whole local hour
 *  that this grid steps over is a candidate of its own, and the grid follows it: Singapore's move
 *  from +07:30 to +08 at 23:30 makes the step after 23:00 read 00:30, past the 00:00 that starts
 *  1 January 1982. A day start off the whole hour, such as Kathmandu's 00:15, gets no tick. */
function hourTicks(from: number, to: number, hours: number, clock: WallClock): GanttTick[] {
  const ticks: GanttTick[] = [];
  const pastHour = (at: number): number => {
    const wall = clock.read(at);
    return (wall.minute * 60 + wall.second) * 1000 + (at % 1000);
  };
  const wholeHourFrom = (at: number): number => {
    const past = pastHour(at);
    return past === 0 ? at : at - past + HOUR;
  };
  // The first day start after the last candidate. Where the clock goes back over midnight, an
  // instant past one day's start can read the date before it, so that start is passed already.
  let following = Number.NEGATIVE_INFINITY;
  const next = (after: number, grid: number): number => {
    if (following <= after) {
      const { day, month, year } = clock.read(after);
      following = clock.dayStart(year, month, day + 1);
      if (following <= after) following = clock.dayStart(year, month, day + 2);
    }
    return following < grid && pastHour(following) === 0 ? following : grid;
  };
  let date: number | undefined;
  for (
    let at = next(from, wholeHourFrom(from));
    at <= to;
    at = next(at, wholeHourFrom(at + HOUR))
  ) {
    const read = clock.read(at);
    const day = utcOf(read.year, read.month, read.day, 0);
    const starts = day !== date && at === clock.dayStart(read.year, read.month, read.day);
    date = day;
    if (read.minute === 0 && read.second === 0 && (starts || read.hour % hours === 0)) {
      ticks.push({ at, day: starts });
    }
  }
  return ticks;
}

/** The local date of the first day start on the axis: the date `from` reads, or the next where
 *  `from` is past that date's start. */
function firstDayStart(from: number, clock: WallClock): WallDate {
  const { day, month, year } = clock.read(from);
  return { day: clock.dayStart(year, month, day) < from ? day + 1 : day, month, year };
}

/** The local date of the last day start on the axis: the date `to` reads, or the date before
 *  where that date's start comes after `to`. */
function lastDayStart(to: number, clock: WallClock): WallDate {
  const { day, month, year } = clock.read(to);
  return { day: clock.dayStart(year, month, day) <= to ? day : day - 1, month, year };
}

/** Local day starts `days` apart up to `to`, starting with `first`, the first day start on the
 *  axis. A date the clock skips whole starts where the next date does, so it gets no tick of its
 *  own. */
function dayTicks(first: WallDate, to: number, days: number, clock: WallClock): GanttTick[] {
  const ticks: GanttTick[] = [];
  for (let count = 0; ; count += 1) {
    const at = clock.dayStart(first.year, first.month, first.day + count * days);
    if (!(at <= to)) return ticks;
    if (ticks.at(-1)?.at !== at) ticks.push({ at, day: true });
  }
}

/** The smallest allowed step that fits: 1, 3, 6 or 12 hours, 1 or 7 days, else 28 days or the
 *  smallest whole multiple of 28 days that fits (`fourWeekAxis`). */
function axisOf(from: number, to: number, most: number, clock: WallClock): GanttAxis {
  const first = firstDayStart(from, clock);
  const steps = [
    ...HOUR_STEPS.map((hours) => ({
      step: hours * HOUR,
      ticks: () => hourTicks(from, to, hours, clock),
    })),
    ...DAY_STEPS.map((days) => ({
      step: days * DAY,
      ticks: () => dayTicks(first, to, days, clock),
    })),
  ];
  for (const { step, ticks } of steps) {
    if ((to - from) / step > most + 2) continue;
    const laid = ticks();
    if (laid.length <= most) return { from, step, ticks: laid, to };
  }
  return fourWeekAxis(from, to, first, most, clock);
}

/**
 * The axis whose ticks stand the smallest whole multiple of 28 days apart that puts at most
 * `most` ticks on it, and no tick where none is allowed (R4). It works the step out from the
 * first and the last day start on the axis and lays only the ticks it keeps, so its work grows
 * with `most`, not with the span.
 *
 * Each local day starts after the day before it, so the ticks `step` days apart are the starts of
 * the dates `first + j * step` up to the last day start on the axis, `days` days after `first`:
 * `floor(days / step) + 1` of them. That is at most `most` exactly where
 * `days < step * most`, so the smallest multiple of 28 days that fits is
 * `28 * (floor(days / (28 * most)) + 1)`, and the multiple before it lays at least `most + 1`.
 * Both count calendar days, so no clock change on the axis moves them.
 */
function fourWeekAxis(
  from: number,
  to: number,
  first: WallDate,
  most: number,
  clock: WallClock
): GanttAxis {
  const allowed = Math.floor(most);
  if (allowed < 1) return { from, step: FOUR_WEEKS * DAY, ticks: [], to };
  const last = lastDayStart(to, clock);
  const days =
    (utcOf(last.year, last.month, last.day, 0) - utcOf(first.year, first.month, first.day, 0)) /
    DAY;
  const step = FOUR_WEEKS * (Math.floor(Math.max(days, 0) / (FOUR_WEEKS * allowed)) + 1);
  return { from, step: step * DAY, ticks: dayTicks(first, to, step, clock), to };
}

/**
 * The chip of `task` that names `needed` as a need: the first `needs` pointer of `task` that
 * names it (`neededId`), or undefined where no chip of `task` points at `needed`.
 *
 * The chart names each need by this chip's own name, as the tree names it (`buildIssueTree`):
 * the needed task's first line, and the page's word for its kind where that task holds no
 * words. The steps' rows draw the same chip through `NodeRow.tsx`'s `Chip`, so the switch
 * changes the drawing alone and no edge is named twice: the view gives the rows no chips
 * renamed by the chart's line for the task, which would be a second naming of what the tree
 * already names.
 */
export function needsChip(task: TreeNode, needed: TreeNode): NodeChip | undefined {
  return task.chips.find((chip) => neededId(task, chip) === needed.id);
}
