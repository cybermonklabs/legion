import type { NodeChip, TreeNode } from "../issue-tree";
import { BLOCK_ATTRIBUTE_LABELS, PLAN_WORDS } from "../page-words";

/**
 * The Gantt chart's one order (`planOrder`) and one layout (`planChart`), over rows of the
 * chart's own type (`GanttRow`), whatever they stand for: the plan's tasks, the issues they need
 * and Legion's tasks, which `gantt-rows.ts`' `planTaskRows` makes for the Plan view, and issues,
 * which its `issueRows` makes (dispatch://INFRA-5519 R1, R5).
 *
 * The order. A row its caller gives a place (`GanttRow.place`, the Plan view's read's
 * `plan.position`) stands at that place: the server orders the whole tree of the issue, each task
 * after every task it needs that it gives a place, so the page holds no rule of its own for those
 * rows. Rows its caller puts in one cycle (`GanttRow.cycle`, the read's `plan.cycle`) are one
 * group, drawn as one line that lists them, since no order can put any of them after every row it
 * depends on. That line stands just before the first row with a place that depends on the cycle,
 * directly or through another cycle, and after every row with a place where none does, as the read
 * sorts every node it gives no place after every node it places; the read places each task that
 * waits on a cycle after everything the cycle waits on, so what a cycle holds up stands after its
 * line and what it waits on stands before.
 *
 * A row its caller gives neither, such as an issue a task needs, Legion's run or an issue of
 * `issueRows`, takes the walk `planOrder` held before the read gave places: over the dependencies
 * of both kinds between such rows, it starts from each row no other row of the walk depends on, in
 * the order the rows are handed over, and places a row by first placing each row of the walk it
 * depends on, the same way, and then the row itself. So a row stands below each row it depends on,
 * a chain stays together and reads down the page, and rows that depend on each other, directly or
 * through the rest, are one cycle of the walk. Each group of the walk stands just before the first
 * row with a place that depends on it, directly or through other rows of the walk, or just before
 * the line of a cycle that depends on it where that line stands first, else after every row with a
 * place, in the walk's order.
 *
 * The layout. Each row's times are worked out from the rows it depends on (R2), each row once
 * whatever the order of the entries, so a row with no place plans as one with a place does: its
 * planned start is its actual start once it has one, before that the latest end of the rows it is
 * blocked by once each is known, and for a row blocked by nothing the start its caller gives
 * (`plansFrom`), else now; a caller's mark that the start is not known (`plansFrom: null`) leaves
 * it unknown. Its end is its actual end, else its planned start plus its estimate, no earlier than
 * the end of each row it merges after and, while it is open, than now; a missing estimate, or a
 * row it waits on whose end is not known, leaves its end unknown, and the row then draws no
 * planned bar and says why (`GanttReason`). A dependency inside one cycle is skipped, so each row
 * of a cycle plans from what it depends on outside it, and a dependency on a key no row has is
 * none. The wait line and the overrun hang on the planned bar. An arrow joins two rows where a
 * shape of each meets it (R3), and the axis (R4) spans every shape drawn, now and the end of the
 * due day, in the reader's time zone, with ticks whose words the chart (`GanttChart.tsx`) writes.
 *
 * What a plan task waits on is the read's (`TreeNode.needs`, the read's `plan.needs`), which
 * `planTaskRows` gives each row as its blocked-by dependencies. `needs` is a `block[]` attribute of
 * the plan's own blocks (`packages/envoy/internal/dispatch/pmdoc/schema/blocks.json`), which the
 * tree draws as a chip on the task's row (`tree-read/tree-nodes.ts`' `needsChips`); the chips only
 * name a need (`needsChip`). Every estimate the page draws is written by `sizeWords`.
 *
 * The module is pure: it holds no React, reads no model of its own and makes no request.
 */

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/** The kind of a dependency, named as the issue read names its fields: a row that may start only
 *  once the other has ended, and a row that may end only once the other has. */
export type GanttKind = "blocked_by" | "merge_after";

/** One row a row depends on, by its key, and how. */
export interface GanttDependency {
  readonly key: string;
  readonly kind: GanttKind;
}

/** One row of the chart, whatever it stands for (R1). Every time is in epoch milliseconds. */
export interface GanttRow {
  /** What tells the row from the rest: a plan task's node id, an issue's key, a Legion task's id. */
  readonly key: string;
  /** The row's words where its caller draws no label of its own. */
  readonly label: string;
  /** How long it takes, in whole minutes. */
  readonly estimate?: number;
  /** When it actually started. */
  readonly start?: number;
  /** When it actually ended. */
  readonly end?: number;
  /** The rows it depends on, each by its key and kind; a key no row has is no dependency. */
  readonly dependsOn: readonly GanttDependency[];
  /** Where its caller's order stands it; absent where its caller gives none. */
  readonly place?: number;
  /** The cycle its caller puts it in, by one name on every row of the cycle. */
  readonly cycle?: string;
  /** Where blocked by nothing, the start it plans from; `null` where its caller says its start
   *  is not known; absent where it plans from now. */
  readonly plansFrom?: number | null;
  /** The caller's mark that the row is no longer open, though it holds no actual end. */
  readonly ended?: boolean;
}

/** One row the order stands on a line of its own. */
export interface GanttRowEntry {
  readonly kind: "row";
  readonly row: GanttRow;
}

/** The rows of one cycle, in the order they are handed over: one line that lists them, with no
 *  bar, since no place after every row each depends on can be given to any of them. */
export interface GanttCycle {
  readonly kind: "cycle";
  readonly rows: readonly GanttRow[];
}

/** One place in the chart's order. */
export type GanttEntry = GanttCycle | GanttRowEntry;

/** Where a row stands: a place in the caller's order, a rank among the groups at that place, and
 *  the order among those of one place and rank. */
type Standing = readonly [number, number, number];

/** Orders `one` against `other` for `sort`: by place, then rank, then the order handed over. */
function compareStandings(one: Standing, other: Standing): number {
  for (const [index, value] of one.entries()) {
    const against = other[index] ?? 0;
    if (value !== against) return value < against ? -1 : 1;
  }
  return 0;
}

/**
 * `rows` in the chart's order: each row an entry of its own, and the rows of one cycle one entry
 * (the module's head says where each stands). A row the caller hands over twice is one row, at its
 * first place: the Plan view hands a task over once for each statement it serves.
 */
export function planOrder(rows: readonly GanttRow[]): readonly GanttEntry[] {
  const seen = new Set<string>();
  const held = rows.filter((row) => {
    if (seen.has(row.key)) return false;
    seen.add(row.key);
    return true;
  });
  const at = new Map(held.map((row, index) => [row.key, index]));
  // What each row depends on, by index, of either kind. A dependency on a key no row has is no
  // edge.
  const needs = held.map((row) =>
    row.dependsOn.flatMap((dependency) => {
      const index = at.get(dependency.key);
      return index === undefined ? [] : [index];
    })
  );
  // The rows of the walk: those their caller gives neither a place nor a cycle. The walk's edges
  // join its own rows alone.
  const walks = held.map((row) => row.place === undefined && row.cycle === undefined);
  const walkNeeds = needs.map((needed, index) =>
    walks[index] === true ? needed.filter((one) => walks[one] === true) : []
  );
  // Every row of the walk each row of it depends on, through the rest as well as directly, which
  // tells a cycle of the walk from a chain: a row is in a cycle with every row it reaches that
  // reaches it back.
  const reaches = walkNeeds.map((needed) => {
    const found = new Set<number>();
    const walking = [...needed];
    while (walking.length > 0) {
      const next = walking.pop();
      if (next === undefined || found.has(next)) continue;
      found.add(next);
      walking.push(...(walkNeeds[next] ?? []));
    }
    return found;
  });
  // The group each row is in, named by the earliest row in it: a row with a place on its own,
  // every row of one cycle its caller names, and every row of one cycle of the walk.
  const firstOfCycle = new Map<string, number>();
  const groupOf = held.map((row, index) => {
    if (row.cycle !== undefined) {
      const first = firstOfCycle.get(row.cycle);
      if (first !== undefined) return first;
      firstOfCycle.set(row.cycle, index);
      return index;
    }
    let earliest = index;
    for (const other of reaches[index] ?? []) {
      if (other < earliest && reaches[other]?.has(index) === true) earliest = other;
    }
    return earliest;
  });
  const members = new Map<number, number[]>();
  groupOf.forEach((group, index) => {
    const grouped = members.get(group);
    if (grouped === undefined) members.set(group, [index]);
    else grouped.push(index);
  });
  const entries = new Map<number, GanttEntry>();
  for (const [group, indexes] of members) {
    const grouped = indexes.flatMap((index) => {
      const row = held[index];
      return row === undefined ? [] : [row];
    });
    const first = grouped[0];
    const alone =
      grouped.length === 1 &&
      first?.cycle === undefined &&
      !(walks[group] === true && walkNeeds[group]?.includes(group) === true);
    entries.set(
      group,
      alone && first !== undefined ? { kind: "row", row: first } : { kind: "cycle", rows: grouped }
    );
  }
  // Which groups depend on each group, and, between groups of the walk, which each depends on.
  // An edge inside one group is no wait: that is what being one group means.
  const waitedOnBy = new Map<number, Set<number>>();
  const walkWaitsOn = new Map<number, Set<number>>();
  const walkWaitedOn = new Set<number>();
  needs.forEach((needed, index) => {
    const group = groupOf[index] ?? index;
    for (const one of needed) {
      const before = groupOf[one] ?? one;
      if (before === group) continue;
      const waiting = waitedOnBy.get(before) ?? new Set<number>();
      waiting.add(group);
      waitedOnBy.set(before, waiting);
      if (walks[group] !== true || walks[before] !== true) continue;
      const waits = walkWaitsOn.get(group) ?? new Set<number>();
      waits.add(before);
      walkWaitsOn.set(group, waits);
      walkWaitedOn.add(before);
    }
  });
  // The walk's order: a depth-first walk that places the groups of the walk a group depends on,
  // each the same way and in the order handed over, before the group itself, starting from each
  // group no group of the walk depends on. Groups never wait on each other in a circle: the rows
  // of such a circle would be one group.
  const walkOrder = new Map<number, number>();
  const visited = new Set<number>();
  const walk = (group: number): void => {
    if (visited.has(group)) return;
    visited.add(group);
    for (const before of [...(walkWaitsOn.get(group) ?? [])].sort((one, other) => one - other)) {
      walk(before);
    }
    walkOrder.set(group, walkOrder.size);
  };
  for (const group of [...members.keys()].sort((one, other) => one - other)) {
    if (walks[group] === true && !walkWaitedOn.has(group)) walk(group);
  }
  // Where a group of the walk is anchored: the place of the first group outside the walk that
  // depends on it, directly or through other groups of the walk - a row at its place, or a cycle
  // where its line stands, so a row of the walk stands above every row it holds up - and undefined
  // where no group outside the walk depends on it.
  const anchors = new Map<number, number | undefined>();
  const anchorOf = (group: number): number | undefined => {
    if (anchors.has(group)) return anchors.get(group);
    let before: number | undefined;
    const anchorAt = (place: number | undefined): void => {
      if (place !== undefined) before = Math.min(before ?? place, place);
    };
    for (const after of waitedOnBy.get(group) ?? []) {
      const waiting = entries.get(after);
      if (walks[after] === true) anchorAt(anchorOf(after));
      else if (waiting?.kind === "row") anchorAt(waiting.row.place ?? Number.POSITIVE_INFINITY);
      else anchorAt(placeOf(after)[0]);
    }
    anchors.set(group, before);
    return before;
  };
  // Where each group outside the walk stands: a row at its place, a cycle just before the first
  // row with a place that depends on it, directly or through another cycle, or after every place
  // where none does, ranked before that row and one rank lower than the lowest cycle that depends
  // on it there.
  const places = new Map<number, readonly [number, number]>();
  const placeOf = (group: number): readonly [number, number] => {
    const placed = places.get(group);
    if (placed !== undefined) return placed;
    const entry = entries.get(group);
    let place: readonly [number, number];
    if (entry?.kind === "row") {
      place = [entry.row.place ?? Number.POSITIVE_INFINITY, 0];
    } else {
      let before = Number.POSITIVE_INFINITY;
      let rank = -1;
      for (const after of waitedOnBy.get(group) ?? []) {
        if (walks[after] === true) continue;
        const waiting = entries.get(after);
        if (waiting?.kind === "row") {
          before = Math.min(before, waiting.row.place ?? Number.POSITIVE_INFINITY);
          continue;
        }
        const [otherBefore, otherRank] = placeOf(after);
        before = Math.min(before, otherBefore);
        rank = Math.min(rank, otherRank - 1);
      }
      place = [before, rank];
    }
    places.set(group, place);
    return place;
  };
  // A group of the walk stands at its anchor, before every other group there, or after every
  // group where nothing outside the walk depends on it; the walk's groups of one place stand in
  // the walk's order, and the rest in the order they are handed over.
  const standingOf = (group: number): Standing => {
    if (walks[group] !== true) return [...placeOf(group), group];
    const anchor = anchorOf(group);
    const order = walkOrder.get(group) ?? group;
    return anchor === undefined
      ? [Number.POSITIVE_INFINITY, 0, order]
      : [anchor, Number.NEGATIVE_INFINITY, order];
  };
  return [...entries.keys()]
    .sort((one, other) => compareStandings(standingOf(one), standingOf(other)))
    .flatMap((group) => {
      const entry = entries.get(group);
      return entry === undefined ? [] : [entry];
    });
}

/**
 * A size in the words a person reads it in: minutes below an hour ("45 min"), and from an hour
 * on whole hours and the minutes left ("1 h", "1 h 30 min", "10 h"). `minutes` is a whole number
 * of minutes, as the read answers a task's size (`TreeNode.size`). Every estimate the page draws
 * is written by this one function.
 */
export function sizeWords(minutes: number): string {
  if (minutes < 60) return `${minutes} ${PLAN_WORDS.minutes}`;
  const hours = Math.floor(minutes / 60);
  const rest = minutes % 60;
  return rest === 0
    ? `${hours} ${PLAN_WORDS.hours}`
    : `${hours} ${PLAN_WORDS.hours} ${rest} ${PLAN_WORDS.minutes}`;
}

/** One shape on the time axis, from one instant to a later one. */
export interface GanttSpan {
  readonly from: number;
  readonly to: number;
}

/** Why a row draws no planned bar (Reading 9 of INFRA-5519's plan): its caller says its start is
 *  not known (a task of an issue under the issue, named by its issue); it waits on a row, the
 *  first in the chart's order it depends on whose end is not known; or it holds no estimate. */
export type GanttReason =
  | { readonly kind: "start-unknown" }
  | { readonly kind: "waits"; readonly key: string }
  | { readonly kind: "no-estimate" };

/** What the chart draws of one row (R2): each shape where it draws one. */
export interface GanttBars {
  readonly kind: "row";
  readonly row: GanttRow;
  /** From the actual start to the actual end, or to now while the row has none. */
  readonly actual?: GanttSpan;
  /** From the planned start to the planned start plus the estimate, where both its planned start
   *  and its end are known. */
  readonly planned?: GanttSpan;
  /** From the planned end to the end of the rows it merges after, where they end later and the row
   *  holds no actual end. */
  readonly wait?: GanttSpan;
  /** From the planned end to now, while the row is open and now is past its planned end. */
  readonly overrun?: GanttSpan;
  /** Its end, where it is known. */
  readonly end?: number;
  /** Why it draws no planned bar; absent where it draws one. */
  readonly reason?: GanttReason;
}

/** One line of the chart, in the order's order: a row's shapes, or a cycle's one line. */
export type GanttLine = GanttBars | GanttCycle;

/** One arrow between the end of the row depended on (`from`, at `fromAt`) and the dependent
 *  (`to`, at `toAt`): its start for blocked by, its end for merge after (R3). */
export interface GanttArrow {
  readonly from: string;
  readonly fromAt: number;
  readonly kind: GanttKind;
  readonly to: string;
  readonly toAt: number;
  /** Whether the actual times break its order. */
  readonly warning: boolean;
}

/** One tick of the axis: its instant, and whether it stands at the start of a day in the reader's
 *  zone, where the chart names its date and else its hour. */
export interface GanttTick {
  readonly at: number;
  readonly day: boolean;
}

/** The chart's one time axis (R4): its span, the time between two ticks and the ticks. */
export interface GanttAxis {
  readonly from: number;
  readonly step: number;
  readonly ticks: readonly GanttTick[];
  readonly to: number;
}

/** The chart as `planChart` answers it. */
export interface GanttLayout {
  readonly arrows: readonly GanttArrow[];
  readonly axis: GanttAxis;
  /** The instant the due day ends in the reader's zone; absent with no due date. */
  readonly due?: number;
  readonly now: number;
  readonly rows: readonly GanttLine[];
}

/** What the layout is worked out at. */
export interface GanttOptions {
  /** The issue's due date, as `YYYY-MM-DD` (INFRA-5517's R1). */
  readonly due?: string | undefined;
  readonly now: number;
  /** The most ticks the chart's axis has room for. */
  readonly ticks: number;
  /** The reader's time zone. */
  readonly timeZone: string;
}

/** The times of one row the shapes are drawn from: its planned start, its planned end and its end
 *  where each is known, the latest end of the rows it merges after, and whether it is open. */
interface RowTimes {
  readonly end?: number;
  readonly merged?: number;
  readonly open: boolean;
  readonly plannedEnd?: number;
  readonly start?: number;
}

/** The latest of `ends`, where each is known; `fallback` where there is none. */
function latest(ends: readonly (number | undefined)[], fallback: number): number | undefined {
  let found = fallback;
  for (const end of ends) {
    if (end === undefined) return undefined;
    found = Math.max(found, end);
  }
  return found;
}

/**
 * The chart over `entries`, the chart's order (`planOrder`), at `now` in the reader's `timeZone`,
 * with at most `ticks` ticks on its axis where any step allows so few, and the end of the `due`
 * day marked where it is given (R2, R3, R4).
 */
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
  // The rows each row depends on: rows the chart holds, none of them itself or a row of its own
  // cycle.
  const dependenciesOf = (row: GanttRow): readonly GanttDependency[] => {
    const cycle = cycleOf.get(row.key);
    return row.dependsOn.filter(
      (dependency) =>
        dependency.key !== row.key &&
        rowOf.has(dependency.key) &&
        (cycle === undefined || cycleOf.get(dependency.key) !== cycle)
    );
  };
  // Each row's times, worked out once from the rows it depends on. A dependency the walk meets
  // again on its own way down - rows that depend on each other and that their caller put in no
  // cycle - is skipped there, as one inside a cycle is.
  const times = new Map<string, RowTimes>();
  const walking = new Set<string>();
  const timesOf = (row: GanttRow): RowTimes => {
    const held = times.get(row.key);
    if (held !== undefined) return held;
    walking.add(row.key);
    const dependencies = dependenciesOf(row);
    const endsOf = (kind: GanttKind) =>
      dependencies.flatMap((dependency) => {
        const other = rowOf.get(dependency.key);
        return dependency.kind !== kind || other === undefined || walking.has(other.key)
          ? []
          : [timesOf(other).end];
      });
    const blockers = endsOf("blocked_by");
    const merged = latest(endsOf("merge_after"), Number.NEGATIVE_INFINITY);
    let start = row.start;
    if (start === undefined && row.plansFrom !== null) {
      start =
        blockers.length === 0 ? (row.plansFrom ?? now) : latest(blockers, Number.NEGATIVE_INFINITY);
    }
    const open = row.end === undefined && row.ended !== true;
    const plannedEnd =
      start === undefined || row.estimate === undefined ? undefined : start + row.estimate * MINUTE;
    let end = row.end;
    if (end === undefined && plannedEnd !== undefined && merged !== undefined) {
      end = Math.max(plannedEnd, merged, open ? now : Number.NEGATIVE_INFINITY);
    }
    walking.delete(row.key);
    const found: RowTimes = {
      ...(end === undefined ? {} : { end }),
      ...(merged === undefined || merged === Number.NEGATIVE_INFINITY ? {} : { merged }),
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
    const { end, merged, open, plannedEnd, start } = timesOf(row);
    const planned =
      start === undefined || plannedEnd === undefined || end === undefined
        ? undefined
        : { from: start, to: plannedEnd };
    // Why it draws no planned bar (Reading 9): its caller's mark, else the first row in the
    // chart's order it depends on whose end is not known, else its missing estimate.
    let reason: GanttReason | undefined;
    if (planned === undefined && row.start === undefined && row.plansFrom === null) {
      reason = { kind: "start-unknown" };
    } else if (planned === undefined) {
      const waitsOn = dependenciesOf(row)
        .filter((dependency) => {
          const other = rowOf.get(dependency.key);
          return other !== undefined && timesOf(other).end === undefined;
        })
        .sort(
          (one, other) =>
            (drawnAt.get(one.key) ?? Number.POSITIVE_INFINITY) -
            (drawnAt.get(other.key) ?? Number.POSITIVE_INFINITY)
        )[0];
      reason =
        waitsOn === undefined ? { kind: "no-estimate" } : { key: waitsOn.key, kind: "waits" };
    }
    return {
      kind: "row",
      row,
      ...(row.start === undefined ? {} : { actual: { from: row.start, to: row.end ?? now } }),
      ...(planned === undefined ? {} : { planned }),
      ...(planned === undefined ||
      row.end !== undefined ||
      merged === undefined ||
      merged <= planned.to
        ? {}
        : { wait: { from: planned.to, to: merged } }),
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
    [bars.actual, bars.planned, bars.wait, bars.overrun].flatMap((shape) =>
      shape === undefined ? [] : [shape]
    );
  // One arrow for each dependency where a shape of the row depended on ends at its end and a shape
  // of the dependent starts (blocked by) or ends (merge after) where the arrow meets it (Readings
  // 6 and 7).
  const arrows = lines.flatMap((line): GanttArrow[] => {
    if (line.kind === "cycle") return [];
    const { row } = line;
    const dependent = timesOf(row);
    return dependenciesOf(row).flatMap((dependency): GanttArrow[] => {
      const before = barsOf.get(dependency.key);
      const fromAt = before?.end;
      if (before === undefined || fromAt === undefined) return [];
      if (!shapesOf(before).some((shape) => shape.to === fromAt)) return [];
      const ended = before.row.end;
      if (dependency.kind === "blocked_by") {
        const toAt = row.start ?? dependent.start;
        if (toAt === undefined || !shapesOf(line).some((shape) => shape.from === toAt)) return [];
        const warning = row.start !== undefined && (ended === undefined || ended > row.start);
        return [{ from: dependency.key, fromAt, kind: "blocked_by", to: row.key, toAt, warning }];
      }
      const toAt = row.end ?? line.wait?.to ?? dependent.end;
      if (toAt === undefined || !shapesOf(line).some((shape) => shape.to === toAt)) return [];
      const warning = row.end !== undefined && (ended === undefined || ended > row.end);
      return [{ from: dependency.key, fromAt, kind: "merge_after", to: row.key, toAt, warning }];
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

/** An instant as the reader's wall clock reads it. */
interface WallTime {
  readonly day: number;
  readonly hour: number;
  readonly minute: number;
  readonly month: number;
  readonly second: number;
  readonly year: number;
}

/** The reader's wall clock in `timeZone`: what an instant reads as there, and the instant a wall
 *  date and hour there stands for. */
interface WallClock {
  readonly instant: (year: number, month: number, day: number, hour: number) => number;
  readonly read: (at: number) => WallTime;
}

function wallClock(timeZone: string): WallClock {
  const format = new Intl.DateTimeFormat("en-US", {
    day: "numeric",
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
    return {
      day: part("day"),
      hour: part("hour"),
      minute: part("minute"),
      month: part("month"),
      second: part("second"),
      year: part("year"),
    };
  };
  // How far the wall clock stands ahead of UTC at `at`.
  const offsetAt = (at: number): number => {
    const wall = read(at);
    const whole = Math.floor(at / 1000) * 1000;
    return (
      Date.UTC(wall.year, wall.month - 1, wall.day, wall.hour, wall.minute, wall.second) - whole
    );
  };
  // The wall time read as UTC, less the offset there; read again at that instant, since the offset
  // can change between the two.
  const instant = (year: number, month: number, day: number, hour: number): number => {
    const wall = Date.UTC(year, month - 1, day, hour);
    return wall - offsetAt(wall - offsetAt(wall));
  };
  return { instant, read };
}

/** The instant the day `date` (`YYYY-MM-DD`) ends on the reader's wall clock: the next day's
 *  midnight there. A date written otherwise marks nothing. */
function dayEnd(date: string, clock: WallClock): number | undefined {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/u.exec(date);
  if (match === null) return undefined;
  return clock.instant(Number(match[1]), Number(match[2]), Number(match[3]) + 1, 0);
}

/** The steps two ticks may stand apart, in hours, from the shortest up (R4). */
const HOUR_STEPS = [1, 3, 6, 12];

/** The steps two ticks of days may stand apart, in days, after the steps of hours: the last is
 *  the coarsest, the axis's step where none puts few enough ticks on it. */
const DAY_STEPS = [1, 7, 28] as const;

/** The ticks every `hours` hours on [`from`, `to`]: where the wall clock reads a whole hour that
 *  is a whole multiple of the step from midnight. */
function hourTicks(from: number, to: number, hours: number, clock: WallClock): GanttTick[] {
  const ticks: GanttTick[] = [];
  // The first whole hour of the wall clock at or after `from`, then each hour after it: a change
  // of the clock by a whole hour keeps the next instant on a whole hour.
  const wall = clock.read(from);
  const past = (wall.minute * 60 + wall.second) * 1000 + (from % 1000);
  for (let at = past === 0 ? from : from - past + HOUR; at <= to; at += HOUR) {
    const read = clock.read(at);
    if (read.minute === 0 && read.second === 0 && read.hour % hours === 0) {
      ticks.push({ at, day: read.hour === 0 });
    }
  }
  return ticks;
}

/** The ticks every `days` days on [`from`, `to`]: at the wall clock's midnight, from the first
 *  midnight at or after `from`. */
function dayTicks(from: number, to: number, days: number, clock: WallClock): GanttTick[] {
  const wall = clock.read(from);
  const first = clock.instant(wall.year, wall.month, wall.day, 0) < from ? wall.day + 1 : wall.day;
  const ticks: GanttTick[] = [];
  for (let count = 0; ; count += 1) {
    const at = clock.instant(wall.year, wall.month, first + count * days, 0);
    if (!(at <= to)) return ticks;
    ticks.push({ at, day: true });
  }
}

/**
 * The axis over [`from`, `to`]: its ticks at the smallest step of 1, 3, 6 and 12 hours and 1, 7
 * and 28 days that puts at most `most` ticks on it, and at 28 days where none does (R4). A step
 * whose ticks plainly outnumber `most` - more than two past it, which a change of the clock cannot
 * make up - is not laid out.
 */
function axisOf(from: number, to: number, most: number, clock: WallClock): GanttAxis {
  const steps = [
    ...HOUR_STEPS.map((hours) => ({
      step: hours * HOUR,
      ticks: () => hourTicks(from, to, hours, clock),
    })),
    ...DAY_STEPS.map((days) => ({
      step: days * DAY,
      ticks: () => dayTicks(from, to, days, clock),
    })),
  ];
  for (const { step, ticks } of steps) {
    if ((to - from) / step > most + 2) continue;
    const laid = ticks();
    if (laid.length <= most) return { from, step, ticks: laid, to };
  }
  const coarsest = DAY_STEPS[DAY_STEPS.length - 1];
  return { from, step: coarsest * DAY, ticks: dayTicks(from, to, coarsest, clock), to };
}

/**
 * The chip of `task` that names `needed` as a need: the `needs` chip whose tuple's far end is
 * `needed` (`NodeChip.node`), or undefined where no chip of `task` points at `needed`.
 *
 * The chart names each need by this chip's own name, as the tree names it (`buildIssueTree`):
 * the needed task's first line, and the page's word for its kind where that task holds no
 * words. The steps' rows draw the same chip through `NodeRow.tsx`'s `Chip`, so the switch
 * changes the drawing alone and no edge is named twice: the view gives the rows no chips
 * renamed by the chart's line for the task, which would be a second naming of what the tree
 * already names.
 */
export function needsChip(task: TreeNode, needed: TreeNode): NodeChip | undefined {
  return task.chips.find(
    (chip) => chip.label === BLOCK_ATTRIBUTE_LABELS.needs && chip.node === needed.id
  );
}
