/**
 * Cuts the life of one issue into spans by what it waited on, from the records alone.
 *
 * Each moment takes the first state in `statePriority` that holds then: an open ask or approval
 * request, a record that could not be read (unknown, with its reason), GitHub's merge queue, an
 * approval with nothing pushed since and no queue entry, a review, CI running, a failed check nobody
 * fixed, a draft, then work recorded (an event by an agent or a person in the `workHours` before),
 * and last nothing recorded. The order says which wait colours a moment, not which one held the
 * work up: the records cannot tell that.
 */

export type Ref = { label: string; href: string };
export type WaitState =
  | "person"
  | "unknown"
  | "queue"
  | "approved"
  | "review"
  | "ci"
  | "failed"
  | "draft";
export type State = WaitState | "work" | "idle";
export const statePriority: readonly State[] = [
  "person",
  "unknown",
  "queue",
  "approved",
  "review",
  "ci",
  "failed",
  "draft",
  "work",
  "idle",
];

/** A time the issue was open; `to` is null while it is still open. */
export type Interval = { from: number; to: number | null };

export type Wait = {
  state: WaitState;
  from: number;
  /** Null while it still waits. */
  to: number | null;
  /** What waited, in a few words, such as "Waited for review". */
  what: string;
  /** The thing that waited, in its own words: a pull request's title or an ask's question. */
  subject: string;
  /** The person it waited on, for a person wait. */
  who: string | null;
  /** Why the records cannot decide, for an unknown interval. */
  reason: string | null;
  /** How the wait ended, where the records say it: "answered by Avery Lee". */
  ended?: string | null;
  /** For an unknown interval that hides only CI: it ranks between review and CI. */
  hides?: "ci";
  ref: Ref;
};

export type Span = {
  state: State;
  from: number;
  to: number;
  /** The span runs to now and one of its causes still waits. */
  open: boolean;
  /**
   * The records behind the span: the waits of its state that cover it, or, in a work lane, the
   * events that mark it.
   */
  causes: Cause[];
};

/** A record behind a span: a wait, or an event of work. */
export type Cause = Omit<Wait, "state" | "hides">;

export type PartitionInput = {
  lifetimes: readonly Interval[];
  waits: readonly Wait[];
  /** Times of events by an agent or a person. */
  work: readonly number[];
  now: number;
  workHours: number;
};

const rank = new Map(statePriority.map((state, index) => [state, index]));
const rankOf = (item: Wait) =>
  item.state === "unknown" && item.hides === "ci"
    ? (rank.get("ci") as number) - 0.5
    : (rank.get(item.state) as number);

export function partition({
  lifetimes,
  waits: given,
  work,
  now,
  workHours,
}: PartitionInput): Span[] {
  // A wait that ends before it starts covers no time; the sweep below would never close it.
  const waits = given.filter((item) => (item.to ?? now) > item.from);
  const workMs = workHours * 3_600_000;
  const sortedWork = [...work].sort((a, b) => a - b);
  /** Whether an event in the `workHours` before covers all of [from, to). */
  const worked = (from: number, to: number) => {
    let low = 0;
    let high = sortedWork.length - 1;
    let found = -1;
    while (low <= high) {
      const middle = (low + high) >> 1;
      if ((sortedWork[middle] as number) <= from) {
        found = middle;
        low = middle + 1;
      } else high = middle - 1;
    }
    return found >= 0 && (sortedWork[found] as number) + workMs >= to;
  };
  const starts = [...waits].sort((a, b) => a.from - b.from);
  const ends = [...waits].sort((a, b) => (a.to ?? now) - (b.to ?? now));
  const spans: Span[] = [];
  for (const life of lifetimes) {
    const start = life.from;
    const end = Math.min(life.to ?? now, now);
    if (end <= start) continue;
    const cuts = new Set([start, end]);
    for (const item of waits) {
      cuts.add(item.from);
      cuts.add(item.to ?? now);
    }
    for (const t of sortedWork) {
      cuts.add(t);
      cuts.add(t + workMs);
    }
    const points = [...cuts].filter((t) => t >= start && t <= end).sort((a, b) => a - b);
    const active = new Set<Wait>();
    let nextStart = 0;
    let nextEnd = 0;
    for (let index = 0; index + 1 < points.length; index++) {
      const from = points[index] as number;
      const to = points[index + 1] as number;
      while (nextStart < starts.length && (starts[nextStart] as Wait).from <= from)
        active.add(starts[nextStart++] as Wait);
      while (nextEnd < ends.length && ((ends[nextEnd] as Wait).to ?? now) <= from)
        active.delete(ends[nextEnd++] as Wait);
      let best: Wait | null = null;
      for (const item of active) if (best === null || rankOf(item) < rankOf(best)) best = item;
      const state: State = best ? best.state : worked(from, to) ? "work" : "idle";
      const causes = best ? [...active].filter((item) => rankOf(item) === rankOf(best)) : [];
      const open = to === now && life.to === null && causes.some((item) => item.to === null);
      const last = spans.at(-1);
      if (last && last.state === state && last.to === from) {
        last.to = to;
        last.open = open;
        for (const cause of causes) if (!last.causes.includes(cause)) last.causes.push(cause);
      } else {
        spans.push({ state, from, to, open, causes });
      }
    }
  }
  return spans;
}

/** The times an issue was open, from its creation and its closes and reopens, oldest first. */
export function lifetimesFrom(
  createdAt: number,
  changes: readonly { at: number; closed: boolean }[]
): Interval[] {
  const lives: Interval[] = [];
  let current: Interval | null = { from: createdAt, to: null };
  for (const change of [...changes].sort((a, b) => a.at - b.at)) {
    if (change.closed && current) {
      lives.push({ from: current.from, to: change.at });
      current = null;
    } else if (!change.closed && !current) {
      current = { from: change.at, to: null };
    }
  }
  if (current) lives.push(current);
  return lives;
}

export type ListedWait = Omit<Wait, "to"> & { to: number; key: string; ms: number; open: boolean };

/**
 * The longest waits of the tree, each record once: how long each waited while its issue was
 * open, longest first. An unknown interval is not a wait.
 */
export function longestWaits(
  rows: readonly { key: string; lifetimes: readonly Interval[]; waits: readonly Wait[] }[],
  now: number,
  limit: number
): ListedWait[] {
  const byRecord = new Map<string, ListedWait>();
  for (const row of rows) {
    for (const item of row.waits) {
      if (item.state === "unknown") continue;
      let ms = 0;
      let first: number | null = null;
      let last: number | null = null;
      for (const life of row.lifetimes) {
        const from = Math.max(item.from, life.from);
        const to = Math.min(item.to ?? now, life.to ?? now, now);
        if (to <= from) continue;
        ms += to - from;
        first ??= from;
        last = to;
      }
      if (first === null || last === null) continue;
      const open = item.to === null && last === now;
      const id = `${item.state} ${item.ref.href}`;
      const known = byRecord.get(id);
      if (known && known.ms >= ms) continue;
      byRecord.set(id, { ...item, key: row.key, from: first, to: last, ms, open });
    }
  }
  return [...byRecord.values()].sort((a, b) => b.ms - a.ms).slice(0, limit);
}
