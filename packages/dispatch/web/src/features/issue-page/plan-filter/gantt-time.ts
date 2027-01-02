/**
 * The Gantt chart's local-time calendar: the reader's wall clock in a time zone (`wallClock`),
 * the end of a due day (`dayEnd`), and the axis with its ticks (`axisOf`), for every year the
 * API accepts, 1 to 9999. `planChart` (`plan-order.ts`) lays its axis out with them. All of it is
 * pure: no React, reads or clock.
 */

export const MINUTE = 60_000;
export const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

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

export interface WallClock {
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
export function utcOf(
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

export function wallClock(timeZone: string): WallClock {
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
export function dayEnd(date: string, clock: WallClock): number | undefined {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/u.exec(date);
  if (match === null) return undefined;
  return clock.dayStart(Number(match[1]), Number(match[2]), Number(match[3]) + 1);
}

const HOUR_STEPS = [1, 3, 6, 12];
const DAY_STEPS = [1, 2, 7];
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

/** The smallest allowed step that fits: 1, 3, 6 or 12 hours, 1, 2 or 7 days, else 28 days or the
 *  smallest whole multiple of 28 days that fits (`fourWeekAxis`). */
export function axisOf(
  from: number,
  to: number,
  most: number,
  clock: WallClock,
  room: (tick: GanttTick) => number = () => 0
): GanttAxis {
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
    if (laid.length <= most && crowding(laid, room) <= 1) return { from, step, ticks: laid, to };
  }
  return fourWeekAxis(from, to, first, most, clock, room);
}

function crowding(ticks: readonly GanttTick[], room: (tick: GanttTick) => number): number {
  return Math.max(
    0,
    ...ticks.slice(1).map((tick, index) => room(tick) / (tick.at - (ticks[index]?.at ?? tick.at)))
  );
}

/**
 * The axis whose ticks stand the smallest whole multiple of 28 days apart that puts at most
 * `most` ticks on it, and no tick where none is allowed (R4). Where the words of a tick need more
 * than the time since the tick before (`room`), it takes the multiple that would give those words
 * their room. It works the step out from the first and the last day start on the axis and lays at
 * most `most` ticks for each multiple it tries, so its work grows with `most`, not with the span.
 *
 * Each local day starts after the day before it, so the ticks `step` days apart are the starts of
 * the dates `first + j * step` up to the last day start on the axis, `days` days after `first`:
 * `floor(days / step) + 1` of them. That is at most `most` exactly where
 * `days < step * most`, so the smallest multiple of 28 days that lays no more is
 * `28 * (floor(days / (28 * most)) + 1)`, and the multiple before it lays at least `most + 1`.
 * Both count calendar days, so no clock change on the axis moves them.
 */
function fourWeekAxis(
  from: number,
  to: number,
  first: WallDate,
  most: number,
  clock: WallClock,
  room: (tick: GanttTick) => number
): GanttAxis {
  const allowed = Math.floor(most);
  if (allowed < 1) return { from, step: FOUR_WEEKS * DAY, ticks: [], to };
  const last = lastDayStart(to, clock);
  const days =
    (utcOf(last.year, last.month, last.day, 0) - utcOf(first.year, first.month, first.day, 0)) /
    DAY;
  let multiple = Math.floor(Math.max(days, 0) / (FOUR_WEEKS * allowed)) + 1;
  for (;;) {
    const step = FOUR_WEEKS * multiple;
    const ticks = dayTicks(first, to, step, clock);
    const crowded = crowding(ticks, room);
    if (crowded <= 1) return { from, step: step * DAY, ticks, to };
    multiple = Math.ceil(multiple * crowded);
  }
}
