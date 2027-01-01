import type { TimelineRole } from "../../../api/types";
import type { Since, TaskState, Zoom } from "./timeline-arithmetic";

const TITLE_LENGTH = 40;

function cut(title: string): string {
  if (title.length <= TITLE_LENGTH) return title;
  const space = title.slice(0, TITLE_LENGTH + 1).lastIndexOf(" ");
  return `${title.slice(0, space > 0 ? space : TITLE_LENGTH).trimEnd()}…`;
}

export const TIMELINE_WORDS = {
  agents: "Agents",
  agents_most: (most: number) => `up to ${most} at once`,
  agents_now: (open: number, most: number) => `${open} now, up to ${most} at once`,
  agents_strip: (most: number, open: number | undefined, hours: string) =>
    `Agents at work: up to ${most} at once, ${open === undefined ? "" : `${open} now, `}${hours} of agent work in all.`,
  agent_count: (amount: number) => `${amount} agent${amount === 1 ? "" : "s"}`,
  by: (day: string) => `by ${day}`,
  changed: "Changed in the last",
  chart: "Timeline",
  closed: "Closed",
  document: (name: string, day: string | undefined) =>
    day === undefined ? `Document ${name}` : `Document ${name}, ${day}`,
  document_key: "Document",
  due: (day: string) => `Due ${day}`,
  expected: (hours: string) => `${hours} expected`,
  finish: (day: string) => `Expected to finish ${day}`,
  finish_in_time: "in time",
  finish_late: (days: number) => `${days} day${days === 1 ? "" : "s"} late`,
  finish_unestimated: (count: number) =>
    `${count} ${count === 1 ? "task has" : "tasks have"} no estimate.`,
  key: "Key",
  merged_key: "Merged",
  no_date_circle: (next: string) => `no date: waits in a circle with ${cut(next)}`,
  no_date_date: (cause: string) => `no date: waits for ${cut(cause)}, which waits in a circle`,
  no_date_estimate: (cause: string) => `no date: waits for ${cut(cause)}, which has no estimate`,
  no_date_itself: "no date: waits for itself",
  no_date_outside: (cause: string) => `no date: waits for ${cut(cause)}, which is not in the plan`,
  no_estimate: "no estimate",
  no_step: "No step running",
  not_in_plan: "not in the plan",
  now: "Now",
  of_expected: (hours: string) => ` of ${hours} expected`,
  outputs: "Not tied to a task",
  past_due: (hours: string) => `Past the due date, ${hours}`,
  past_due_key: "Past the due date",
  pull_request: {
    closed: "closed",
    draft: "draft",
    merged: (day: string | undefined) => (day === undefined ? "merged" : `merged ${day}`),
    open: "open",
    reviewed: "reviewed",
    waits: "waits for a first review",
  },
  pr_open_key: "PR open",
  pr_waits_key: "PR waits for a first review",
  roles: {
    accept: "Accept",
    implement: "Implement",
    merge: "Merge",
    plan: "Plan",
    review: "Review",
    test: "Test",
  } satisfies Record<TimelineRole, string>,
  run: (
    role: string,
    hours: string,
    started: string,
    ended: string | null | undefined,
    result: string | null
  ) =>
    [
      `${role} ${hours}`,
      `started ${started}`,
      ...(ended === null ? ["still running"] : ended === undefined ? [] : [`ended ${ended}`]),
      ...(result === null ? [] : [result === "failed" ? "sent back" : result]),
    ].join(", "),
  sent_back: (amount: number) => `sent back ${amount}×`,
  sent_back_key: "Sent back",
  since: { day: "day", off: "Off", three_days: "3 days", week: "week" } satisfies Record<
    Since,
    string
  >,
  states: { done: "Done", not_started: "Not started", under_way: "Under way" } satisfies Record<
    TaskState,
    string
  >,
  still_expected: (hours: string) => `Still expected, ${hours}`,
  still_expected_key: "Still expected",
  stopped_key: "Stopped",
  task: "Task",
  tasks: "Tasks",
  unreadable: "Could not load the timeline.",
  waits_for: (title: string, more: number) =>
    more === 0 ? `waits for ${cut(title)}` : `waits for ${cut(title)} and ${more} more`,
  zoom: "Zoom",
  zooms: { all: "All", four_days: "4 days", two_weeks: "2 weeks" } satisfies Record<Zoom, string>,
} as const;
