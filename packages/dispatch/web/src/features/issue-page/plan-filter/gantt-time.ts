export const MINUTE = 60_000;
export const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

export interface GanttTick {
  readonly at: number;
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

type WallDate = Pick<WallTime, "day" | "month" | "year">;

export interface WallClock {
  readonly dayStart: (year: number, month: number, day: number) => number;
  readonly read: (at: number) => WallTime;
}

const GREGORIAN_CYCLE = 146_097 * DAY;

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

const REACH = 17 * HOUR;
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

export function dayEnd(date: string, clock: WallClock): number | undefined {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/u.exec(date);
  if (match === null) return undefined;
  return clock.dayStart(Number(match[1]), Number(match[2]), Number(match[3]) + 1);
}

const HOUR_STEPS = [1, 3, 6, 12];
const DAY_STEPS = [1, 7];
const FOUR_WEEKS = 28;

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

function firstDayStart(from: number, clock: WallClock): WallDate {
  const { day, month, year } = clock.read(from);
  return { day: clock.dayStart(year, month, day) < from ? day + 1 : day, month, year };
}

function lastDayStart(to: number, clock: WallClock): WallDate {
  const { day, month, year } = clock.read(to);
  return { day: clock.dayStart(year, month, day) <= to ? day : day - 1, month, year };
}

function dayTicks(first: WallDate, to: number, days: number, clock: WallClock): GanttTick[] {
  const ticks: GanttTick[] = [];
  for (let count = 0; ; count += 1) {
    const at = clock.dayStart(first.year, first.month, first.day + count * days);
    if (!(at <= to)) return ticks;
    if (ticks.at(-1)?.at !== at) ticks.push({ at, day: true });
  }
}

export function axisOf(from: number, to: number, most: number, clock: WallClock): GanttAxis {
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
