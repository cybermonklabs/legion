import type {
  IssueTimeline,
  TimelineChildIssue,
  TimelineChildStatusSpan,
  TimelineOutsideWrites,
  TimelineRun,
  TimelineTask,
} from "@legion/contracts/dispatch-api-v2";

import type { TimelineDocument, TimelinePullRequest } from "./timeline-arithmetic";

export const TIMELINE_KEY = "CORE-1";
export const TIMELINE_NOW = Date.parse("2026-11-24T19:00:00Z");
const HOUR = 3_600_000;

export function hoursFromNow(hours: number): string {
  return new Date(TIMELINE_NOW + hours * HOUR).toISOString();
}

export function timelineRun(
  role: TimelineRun["role"],
  from: number | null,
  to: number | null,
  extra: Partial<TimelineRun> = {}
): TimelineRun {
  return {
    agent: `${role}-agent`,
    attempt: 1,
    ended_at: to === null ? null : hoursFromNow(to),
    result: to === null ? null : "passed",
    role,
    session_id: `${role}-${from}-${to}`,
    started_at: from === null ? null : hoursFromNow(from),
    ...extra,
  };
}

export function timelineTask(key: string, extra: Partial<TimelineTask> = {}): TimelineTask {
  return {
    done_at: null,
    estimate_minutes: 60,
    in_plan: true,
    key,
    label: `Task ${key}`,
    large_pull_request: null,
    needs: [],
    outputs: [],
    runs: [],
    sent_back: 0,
    slow_first_run_hours: null,
    under_way: false,
    ...extra,
  };
}

export function measuredTimelineTasks(durations: readonly number[]): TimelineTask[] {
  let end = -1;
  return durations.map((hours, index) => {
    const done = end;
    end -= hours;
    return timelineTask(`finished-${index}`, {
      done_at: hoursFromNow(done),
      runs: [timelineRun("implement", end, done)],
    });
  });
}

export function childTask(
  issue: string,
  key: string,
  extra: Partial<TimelineTask> = {}
): TimelineTask {
  return timelineTask(key, {
    issue_key: issue,
    issue_status: "in_progress",
    task_state_known: false,
    ...extra,
  });
}

export function pullRequest(
  number: number,
  extra: Partial<TimelinePullRequest> = {}
): TimelinePullRequest {
  return {
    awaits_first_review: extra.first_review_at === undefined || extra.first_review_at === null,
    closed_at: null,
    draft: false,
    first_review_at: null,
    kind: "pull_request",
    merged_at: null,
    number,
    opened_at: hoursFromNow(-2),
    repo: "example/repo",
    state: "open",
    title: `Change ${number}`,
    url: `https://github.com/example/repo/pull/${number}`,
    ...extra,
  };
}

export function timelineDocument(name: string, at: number): TimelineDocument {
  return {
    at: hoursFromNow(at),
    kind: "document",
    name,
    ref: `dispatch://${TIMELINE_KEY}/artifact/${name}`,
  };
}

export function timelineRead(
  tasks: readonly TimelineTask[] = [],
  extra: Partial<IssueTimeline> = {}
): IssueTimeline {
  return {
    as_of: new Date(TIMELINE_NOW).toISOString(),
    child_issues: [],
    closed_at: null,
    due_date: null,
    estimate_ratio: null,
    folded_agent_spans: [],
    folded_outside_writes: [],
    issue_key: TIMELINE_KEY,
    omitted_child_issues: 0,
    omitted_folded_agent_spans: 0,
    omitted_folded_outside_writes: 0,
    omitted_outside_writes: 0,
    omitted_tasks: 0,
    outputs: [],
    outside_writes: [],
    tasks: [...tasks],
    ...extra,
  };
}

export function childIssue(
  key: string,
  status: TimelineChildIssue["status"],
  extra: Partial<TimelineChildIssue> = {}
): TimelineChildIssue {
  return {
    closed_at: null,
    key,
    parent: TIMELINE_KEY,
    omitted_outside_writes:
      extra.outside_writes === undefined || extra.outside_writes === null ? null : 0,
    omitted_runs: extra.runs === undefined || extra.runs === null ? null : 0,
    outside_writes: null,
    runs: null,
    spans: [],
    status,
    tasks: 0,
    title: `Title of ${key}`,
    ...extra,
  };
}

export function statusSpan(
  status: TimelineChildStatusSpan["status"],
  from: number,
  to: number | null
): TimelineChildStatusSpan {
  return {
    ended_at: to === null ? null : hoursFromNow(to),
    started_at: hoursFromNow(from),
    status,
  };
}

export function outsideWrite(
  session: string,
  from: number,
  to: number,
  writes: number,
  title: string | null = `Agent ${session}`
): TimelineOutsideWrites {
  return {
    from: hoursFromNow(from),
    session_id: session,
    title,
    to: hoursFromNow(to),
    writes,
  };
}
