import type { Since, TaskState, TimelineRole, Zoom } from "./timeline-arithmetic";

const TITLE_LENGTH = 40;

function inSentence(name: string): string {
  return name.replace(/[.!?]+$/u, "");
}

function cut(name: string): string {
  const title = inSentence(name);
  if (title.length <= TITLE_LENGTH) return title;
  const space = title.slice(0, TITLE_LENGTH + 1).lastIndexOf(" ");
  return `${title.slice(0, space > 0 ? space : TITLE_LENGTH).trimEnd()}…`;
}

function orSooner(day: string, sooner: boolean): string {
  return sooner ? `${day} or sooner` : day;
}

export const TIMELINE_WORDS = {
  agents: "Legion's agents",
  agents_most: (most: number, atLeast = false) =>
    `${atLeast ? "at least" : "up to"} ${most} at once`,
  agents_not_known: "not known",
  agents_now: (open: number, most: number, atLeast = false) =>
    atLeast
      ? `at least ${open} now, at least ${most} at once`
      : `${open} now, up to ${most} at once`,
  agents_strip: (most: number, open: number | undefined, hours: string, atLeast = false) =>
    atLeast
      ? `Legion's agents: at least ${most} at once, ${open === undefined ? "" : `at least ${open} now, `}at least ${hours} of running time in all.`
      : `Legion's agents: up to ${most} at once, ${open === undefined ? "" : `${open} now, `}${hours} of running time in all.`,
  agents_strip_not_known: "Legion's agents: not known.",
  agent_count: (amount: number, atLeast = false) =>
    `${atLeast ? "at least " : ""}${amount} agent${amount === 1 ? "" : "s"}`,
  at_least: (hours: string) => `at least ${hours}`,
  by: (day: string) => `by ${day}`,
  changed: "Only what changed in the last",
  changed_short: "Changed in the last",
  changed_shortest: "Changed",
  chart: "Timeline",
  closed: "Closed",
  document: (name: string, day: string | undefined) =>
    day === undefined ? `Document ${name}` : `Document ${name}, ${day}`,
  document_key: "Document",
  due: (day: string) => `Due ${day}`,
  expected: (hours: string) => `${hours} expected`,
  expected_estimate: (hours: string) => `The agent's estimate of the work: ${hours}.`,
  expected_history: (project: string, times: number) =>
    `With reviews, repairs and waits, ${project} tasks take ${Math.round(times * 10) / 10} times that.`,
  expected_history_failed: "The history could not be read.",
  hours_not_known: "hours not known",
  folded: (count: number) => `${count} tasks, not started, no estimate`,
  child_closed: (status: string, day: string | undefined) =>
    day === undefined ? status : `${status} ${day}`,
  child_tasks: (count: number) => `${count} tasks`,
  child_tasks_all: "Tasks:",
  child_runs_failed: "The runs of the issues under it could not be read.",
  child_times_failed: "The times of the issues under it could not be read.",
  children_counts: (finished: number, started: number, notStarted: number) =>
    `All issues under it: ${[
      ...(finished === 0 ? [] : [`${finished} finished`]),
      ...(started === 0 ? [] : [`${started} started`]),
      ...(notStarted === 0 ? [] : [`${notStarted} not started`]),
    ].join(", ")}.`,
  children_finished: (count: number, range: string | undefined) =>
    `${count} ${count === 1 ? "issue" : "issues"} finished${range === undefined ? "" : `, ${range}`}`,
  children_long: (count: number, started: number, days: number) => {
    const still = `been in the same status for more than ${days} days.`;
    if (count < started) {
      return `${count} of the ${started} started ones ${count === 1 ? "has" : "have"} ${still}`;
    }
    return started === 1
      ? `The started one has ${still}`
      : `All ${started} started ones have ${still}`;
  },
  children_not_started: (count: number) =>
    `${count} ${count === 1 ? "issue" : "issues"} not started`,
  children_omitted: (count: number) =>
    `${count} more ${count === 1 ? "issue under it is" : "issues under it are"} left out.`,
  closed_day: (day: string, count: number) => `${day}: ${count} finished`,
  closed_key: "Issues finished",
  in_status_for: (status: string, minutes: number) => {
    const days = Math.floor(minutes / (24 * 60));
    const hours = Math.floor(minutes / 60);
    if (days > 0) return `${status} for ${days} ${days === 1 ? "day" : "days"}`;
    if (hours > 0) return `${status} for ${hours} ${hours === 1 ? "hour" : "hours"}`;
    return `${status} for under an hour`;
  },
  counts: (done: number, underWay: number, notStarted: number) =>
    `${[
      ...(done === 0 ? [] : [`${done} finished`]),
      ...(underWay === 0 ? [] : [`${underWay} started`]),
      ...(notStarted === 0 ? [] : [`${notStarted} not started`]),
    ].join(", ")}.`,
  finish: (day: string, sooner = false) => `Expected to finish about ${orSooner(day, sooner)}`,
  finish_at_once: (most: number, atLeast = false) =>
    atLeast
      ? `At least ${most} ${most === 1 ? "task" : "tasks"} at once so far; the forecast takes ${most}.`
      : `At most ${most} ${most === 1 ? "task" : "tasks"} at once, as so far.`,
  finish_one_at_once: "One task at a time.",
  finish_held: (running: number, most: number) =>
    `No finish date: ${running === 1 ? "a running task has" : `${running} running tasks have`} no expected day, and ${most === 1 ? "one task runs" : `at most ${most} tasks run`} at once.`,
  finish_held_slots: (held: number) =>
    held === 1
      ? "A running task with no expected day holds one of them."
      : `${held} running tasks with no expected day hold ${held} of them.`,
  finish_between: (days: string) => `(${days})`,
  finish_edge: (day: string, sooner = false) => `Finish ${orSooner(day, sooner)}`,
  finish_late: (due: string) => `Late: due ${due}.`,
  milestone_late: (due: string) => `Late: due ${due}.`,
  milestone_may_be_late: (due: string) => `May be late: due ${due}.`,
  milestone_due: (due: string) => `Due ${due}.`,
  milestone_no_due: "No due day.",
  needs_you: "needs you",
  needs_you_title: (title: string) => `Open the question: ${title}`,
  needs_you_more: (count: number) => ` and ${count} more`,
  milestone_asks: "Questions:",
  milestone_ask_state: { answered: "answered", open: "not answered", resolved: "closed" },
  milestone_asks_more: (count: number) => `and ${count} more`,
  milestone_due_label: "Due day",
  milestone_due_control: (name: string) => `Due day of ${name}`,
  milestone_due_clear: (name: string) => `Clear the due day of ${name}`,
  milestone_due_write: (name: string, key: string) => `Due day of ${name} on ${key}`,
  milestone_expected: (day: string) => ` Expected ${day}.`,
  milestone_expected_moved: (day: string) => ` Expected ${day},`,
  milestone_first_said: (day: string) => ` first said ${day}.`,
  milestone_expected_passed: (day: string) => ` Expected ${day}, not done.`,
  milestone_no_estimate: " No estimate.",
  milestone_tasks_point: (day: string, none: number, sooner = false) =>
    none === 0
      ? `Its tasks point to ${orSooner(day, sooner)}.`
      : `Its tasks point to ${orSooner(day, sooner)}; ${none} ${none === 1 ? "task has" : "tasks have"} no date.`,
  milestone_forecast_late: (day: string, sooner = false) =>
    ` Its tasks point to ${orSooner(day, sooner)}.`,
  milestone_estimate_set_by: (who: string, day: string) => `Estimate set by ${who} on ${day}.`,
  milestone_waits_more: (names: readonly string[], more: number) =>
    names.length === 0
      ? `Waits for ${more} ${more === 1 ? "issue" : "issues"} not shown.`
      : more > 0
        ? `Waits for ${names.join(", ")} and ${more} more.`
        : `Waits for ${names.length < 2 ? (names[0] ?? "") : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`}.`,
  milestone_issues: "Issues:",
  milestone_issues_more: (more: number) => `and ${more} more`,
  milestone_issues_hidden: (count: number) =>
    count === 1 ? "1 issue not shown" : `${count} issues not shown`,
  milestone_asks_hidden: (count: number) =>
    count === 1 ? "1 question not shown" : `${count} questions not shown`,
  milestones_unreadable: "The milestones could not be read.",
  milestone_member_closed: (day: string) => `closed ${day}`,
  milestone_no_end: (unseen: number) =>
    unseen > 0
      ? ` No expected end: ${unseen} of its tasks ${unseen === 1 ? "is" : "are"} not on this timeline.`
      : " No expected end: some of its tasks have no date.",
  milestone_done: (day: string, late: number) =>
    late > 0 ? `Done ${day}, ${late} ${late === 1 ? "day" : "days"} late.` : `Done ${day}.`,
  milestone_finished: "All tasks finished, not marked done.",
  milestone_issues_closed: "All issues closed, not marked done.",
  milestone_blocked: (note: string | null) => {
    const reason = TIMELINE_WORDS.milestone_blocked_reason(note);
    return reason === undefined ? "Blocked." : `Blocked: ${reason}`;
  },
  milestone_blocked_lead: (reason: boolean) => (reason ? "Blocked:" : "Blocked."),
  milestone_blocked_reason: (note: string | null) => {
    const said = note?.trim().replace(/[.\s]+$/u, "") ?? "";
    return said === "" ? undefined : `${said}.`;
  },
  milestone_blocked_state: "Blocked",
  milestone_status_set_by: (
    kind: "blocked" | "not_started" | "under_way",
    who: string,
    day: string
  ) =>
    `Marked ${{ blocked: "blocked", not_started: "not started", under_way: "under way" }[kind]} by ${who} on ${day}.`,
  milestone_found: (from: "issues" | "tasks", kind: "done" | "not_started" | "under_way") =>
    kind === "done"
      ? from === "tasks"
        ? "Its tasks are all finished."
        : "Its issues are all closed."
      : `Its ${from} show it ${kind === "under_way" ? "under way" : "not started"}.`,
  milestone_empty: "No tasks in the plan.",
  milestone_tasks: (done: number, of: number) => `${done} of ${of} tasks finished`,
  milestone_unseen: (count: number) => `, ${count} not on this timeline`,
  milestone_missing: (count: number) => `, ${count} no longer in the plan`,
  milestone_hours: (used: string, expected: string) => `${used} used of ${expected} expected`,
  milestone_unestimated: (count: number) =>
    `, ${count} ${count === 1 ? "task" : "tasks"} without an estimate`,
  milestone_range: (early: string, last: string) => `Expected between ${early} and ${last}.`,
  milestone_set_by: (who: string, day: string) => `Due day set by ${who} on ${day}.`,
  milestone_diamond: (name: string, due: string) => `${name}: due ${due}`,
  milestone_phone_due: (due: string) => `Due ${due}`,
  milestone_due_key: "Milestone due day",
  milestone_after_due_key: "After a milestone's due day",
  milestone_outside: "Tasks in no milestone",
  finish_may_be_late: (due: string) => `It may be late: due ${due}.`,
  finish_sooner:
    "Some runs have no end time or were left out of the read, so the work may finish sooner.",
  finish_estimates_only: "Hours as the agents wrote them.",
  finish_no_history: "Hours as the agents wrote them, no history yet.",
  finish_history_failed: "Hours as the agents wrote them; the history could not be read.",
  finish_history: (project: string, times: number, range: string) =>
    `With reviews, repairs and waits, ${project} tasks take ${Math.round(times * 10) / 10} times the agent's estimate ${range}.`,
  finish_range_dates: "The dates in brackets use this range.",
  finish_range: (tasks: number, low: number, high: number) =>
    `(${tasks} finished ${tasks === 1 ? "task" : "tasks"}; half of them took ${Math.round(low * 10) / 10} to ${Math.round(high * 10) / 10} times)`,
  finish_uncounted: (unestimated: number, undated: number) =>
    `${[
      ...(unestimated === 0
        ? []
        : [`${unestimated} ${unestimated === 1 ? "task has" : "tasks have"} no estimate`]),
      ...(undated === 0
        ? []
        : [
            `${undated} ${undated === 1 ? "task has no date and is" : "tasks have no date and are"} not counted`,
          ]),
    ].join(", and ")}.`,
  key: "Key",
  loading: "Loading the timeline…",
  makes_late: (hours: string) => `Still expected, ${hours}, makes the issue late`,
  makes_late_key: "Makes the issue late",
  merged_key: "Merged",
  more_needs: (count: number) => `${count} more ${count === 1 ? "task" : "tasks"}`,
  more_runs: (count: number) => `${count} earlier ${count === 1 ? "run" : "runs"}`,
  more_tasks: (count: number) => `${count} more ${count === 1 ? "task" : "tasks"}`,
  need: (name: string) => inSentence(name),
  no_finish: (why: string) => `No finish date: ${why}.`,
  milestones_unestimated: (count: number) =>
    count === 1 ? "1 milestone has no estimate" : `${count} milestones have no estimate`,
  finish_from_milestones: "The latest day that the owners of its open milestones expect.",
  not_shown: (tasks: number, children: number) =>
    `${[
      ...(tasks === 0 ? [] : [`${tasks} ${tasks === 1 ? "task" : "tasks"}`]),
      ...(children === 0 ? [] : [`${children} ${children === 1 ? "child issue" : "child issues"}`]),
    ].join(" and ")} ${tasks + children === 1 ? "is" : "are"} not shown`,
  no_date_child: (cause: string, issue: string) =>
    `no date: waits for ${cut(cause)}, a task of ${issue} not done yet`,
  no_date_circle: (next: string) => `no date: waits in a circle with ${cut(next)}`,
  no_date_date: (cause: string) => `no date: waits for ${cut(cause)}, which waits in a circle`,
  no_date_estimate: (cause: string) => `no date: waits for ${cut(cause)}, which has no estimate`,
  no_date_itself: "no date: waits for itself",
  no_date_outside: (cause: string) => `no date: waits for ${cut(cause)}, which is not in the plan`,
  no_estimate: "No estimate",
  no_step: "No step running",
  nothing_for: (days: number) => `nothing for ${days} ${days === 1 ? "day" : "days"}`,
  not_in_plan: "not in the plan",
  now: "Now",
  of_expected: (hours: string) => ` of ${hours} expected`,
  open_in_plan: "Open in the plan document",
  omitted: (count: number) => `${count} more ${count === 1 ? "task is" : "tasks are"} left out.`,
  size: (hours: string) => `${hours} estimate`,
  took: "took ",
  took_expected: (hours: string) => `, ${hours} expected`,
  column: (from: string, to: string, merged: number, opened: number, documents: number) => {
    const pulls = (count: number) => (count === 1 ? "pull request" : "pull requests");
    const parts = [
      ...(merged === 0 ? [] : [`${merged} ${pulls(merged)} merged`]),
      ...(opened === 0
        ? []
        : [merged === 0 ? `${opened} ${pulls(opened)} opened` : `${opened} opened`]),
      ...(documents === 0 ? [] : [`${documents} ${documents === 1 ? "document" : "documents"}`]),
    ];
    return `${from} to ${to}: ${parts.join(", ")}`;
  },
  columns: "Pull requests and documents over time",
  outputs: "Not tied to a task",
  outputs_count: (pulls: number, documents: number) =>
    [
      ...(pulls === 0
        ? []
        : [`${pulls.toLocaleString("en-GB")} ${pulls === 1 ? "pull request" : "pull requests"}`]),
      ...(documents === 0
        ? []
        : [`${documents.toLocaleString("en-GB")} ${documents === 1 ? "document" : "documents"}`]),
    ].join(", "),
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
    result: string | null,
    backward: boolean,
    ahead = false
  ) =>
    [
      `${role} ${hours}`,
      `${ahead ? "starts" : "started"} ${started}`,
      ...(ended === null ? ["still running"] : ended === undefined ? [] : [`ended ${ended}`]),
      ...(result === null ? [] : [result === "failed" && backward ? "sent back" : result]),
    ].join(", "),
  claim_step: (
    name: string,
    hours: string,
    started: string,
    ended: string | null,
    dropped: boolean
  ) =>
    [
      `${name} ${hours}`,
      `started ${started}`,
      ended === null ? "still running" : `ended ${ended}`,
      ...(dropped ? ["dropped"] : []),
    ].join(", "),
  claim_step_point: (name: string, at: string, dropped: boolean) =>
    `${name}, ${dropped ? "dropped" : "done"} ${at}, start not known`,
  claim_step_unended: (name: string, started: string, dropped: boolean) =>
    `${name}, started ${started}, ${dropped ? "dropped" : "done"}, end not known`,
  run_of: (run: string, attempt: number) => `${run}, attempt ${attempt}`,
  run_unended: (role: string, started: string, result: string, backward: boolean) =>
    [
      role,
      `started ${started}`,
      "end not known",
      result === "failed" && backward ? "sent back" : result,
    ].join(", "),
  runs_all: "Runs:",
  sent_back: (amount: number) => `sent back ${amount}×`,
  starts_when: (name: string, most: number) =>
    `Starts when ${cut(name)} ends, because at most ${most} ${most === 1 ? "task runs" : "tasks run"} at once.`,
  sent_back_key: "Sent back",
  show_all_short: "All",
  since: { day: "day", off: "Show all", three_days: "3 days", week: "week" } satisfies Record<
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
  time_shown: "Time shown",
  under_an_hour: "under 1h",
  unreadable: "Could not load the timeline.",
  waits_for: (title: string, more: number) =>
    more === 0 ? `waits for ${cut(title)}` : `waits for ${cut(title)} and ${more} more`,
  waits_for_all: "Waits for:",
  waits_for_more: (more: number) => ` and ${more} more`,
  waits_on_this: (count: number) => `${count} tasks wait for this`,
  zooms: { all: "All", four_days: "4 days", two_weeks: "2 weeks" } satisfies Record<Zoom, string>,
} as const;
