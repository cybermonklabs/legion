import type { TimelineChildIssue, TimelineRole } from "../../../api/types";
import { DAY, HOUR, instant, type Span } from "./timeline-arithmetic";
import type { WallClock } from "./timeline-time";

export type ChildGroup = "finished" | "moving" | "waiting";

const WAITING_ORDER = ["todo", "backlog", "triage", "icebox"];

const MOVING_ORDER = ["in_progress", "testing", "needs_review"];

export const CHILD_STATUSES: readonly string[] = MOVING_ORDER;

export const STATUS_ROLES: Readonly<Record<string, TimelineRole>> = {
  in_progress: "implement",
  needs_review: "review",
  testing: "test",
};

export function childGroup(child: Pick<TimelineChildIssue, "closed_at" | "status">): ChildGroup {
  if (child.status === "done" || child.closed_at !== null) return "finished";
  return WAITING_ORDER.includes(child.status) ? "waiting" : "moving";
}

export interface StatusSpan extends Span {
  readonly open: boolean;
  readonly status: string;
}

export function statusSpans(child: TimelineChildIssue, now: number): readonly StatusSpan[] {
  return (child.spans ?? []).flatMap((span) => {
    const from = instant(span.started_at);
    if (from === undefined) return [];
    const ended = instant(span.ended_at);
    const to = ended ?? now;
    return to < from ? [] : [{ from, open: ended === undefined, status: span.status, to }];
  });
}

export function inStatusSince(child: TimelineChildIssue, now: number): number | undefined {
  const spans = statusSpans(child, now);
  let at = spans.findIndex((span) => span.open && span.status === child.status);
  let since = spans[at]?.from;
  while (since !== undefined && at > 0) {
    const before = spans[at - 1];
    if (before === undefined || before.status !== child.status || since - before.to >= HOUR) break;
    since = before.from;
    at -= 1;
  }
  return since;
}

export const STATUS_LIMIT = 4 * DAY;

export function longInStatus(child: TimelineChildIssue, now: number): boolean {
  if (childGroup(child) !== "moving") return false;
  const since = inStatusSince(child, now);
  return since !== undefined && now - since > STATUS_LIMIT;
}

export interface ChildGroups {
  readonly finished: readonly TimelineChildIssue[];
  readonly moving: readonly TimelineChildIssue[];
  readonly waiting: readonly TimelineChildIssue[];
}

function byKey(one: TimelineChildIssue, other: TimelineChildIssue): number {
  return one.key.localeCompare(other.key, "en", { numeric: true });
}

function ranked(value: number, other: number): number {
  return value === other ? 0 : value - other;
}

export function childGroups(children: readonly TimelineChildIssue[], now: number): ChildGroups {
  const of = (group: ChildGroup) => children.filter((child) => childGroup(child) === group);
  const since = (child: TimelineChildIssue) =>
    inStatusSince(child, now) ?? Number.POSITIVE_INFINITY;
  const closed = (child: TimelineChildIssue) =>
    instant(child.closed_at) ?? Number.NEGATIVE_INFINITY;
  const waiting = (child: TimelineChildIssue) => WAITING_ORDER.indexOf(child.status);
  return {
    finished: of("finished").sort(
      (one, other) => ranked(closed(other), closed(one)) || byKey(one, other)
    ),
    moving: of("moving").sort(
      (one, other) => ranked(since(one), since(other)) || byKey(one, other)
    ),
    waiting: of("waiting").sort(
      (one, other) => ranked(waiting(one), waiting(other)) || byKey(one, other)
    ),
  };
}

export function childTimes(groups: ChildGroups, now: number): readonly number[] {
  return [
    ...groups.moving.flatMap((child) => statusSpans(child, now).map((span) => span.from)),
    ...groups.finished.flatMap((child) => instant(child.closed_at) ?? []),
  ];
}

export interface CloseDay extends Span {
  readonly count: number;
}

export function closeDays(
  finished: readonly TimelineChildIssue[],
  clock: WallClock
): readonly CloseDay[] {
  const days = new Map<number, { count: number; to: number }>();
  for (const child of finished) {
    const at = instant(child.closed_at);
    if (at === undefined) continue;
    const wall = clock.read(at);
    const from = clock.dayStart(wall.year, wall.month, wall.day);
    const held = days.get(from);
    if (held === undefined) {
      days.set(from, { count: 1, to: clock.dayStart(wall.year, wall.month, wall.day + 1) });
    } else held.count += 1;
  }
  return [...days]
    .map(([from, { count, to }]) => ({ count, from, to }))
    .sort((one, other) => one.from - other.from);
}

export const CLOSE_CAP = 10;
