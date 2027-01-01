import { actorLabel, ISSUE_STATUSES } from "@legion/contracts";
import type { PrioritiesV2, PriorityIssue, PriorityWork } from "@legion/contracts/dispatch-api-v2";
import { type CommandContext, type DispatchToolResult, optionalStringArray } from "./context";
import { advanceText, claimText, type LiveAgents, liveAgents, sessionsOf } from "./render-issue";

function priorityWorkLine(work: PriorityWork): string {
  const place = (status: string): number => {
    const at = (ISSUE_STATUSES as readonly string[]).indexOf(status);
    return at === -1 ? ISSUE_STATUSES.length : at;
  };
  const standing = Object.entries(work.by_status ?? {})
    .filter(([, count]) => count > 0)
    .sort(([a], [b]) => place(a) - place(b) || a.localeCompare(b));
  const open = standing.reduce((total, [, count]) => total + count, 0);
  return [
    open === 0
      ? "no open issues"
      : `${open} open (${standing.map(([status, count]) => `${status} ${count}`).join(", ")})`,
    `${work.claimed} claimed`,
    `${work.open_asks} open ${work.open_asks === 1 ? "ask" : "asks"}`,
    `${work.closed_last_7_days} closed in the last 7 days`,
    work.newest_event_at === null ? "no events" : `newest event ${work.newest_event_at}`,
  ].join(" · ");
}

function priorityIssueLine(issue: PriorityIssue, agents: LiveAgents | undefined): string {
  const advances = issue.advances ?? [];
  const moved =
    issue.moved_at === null
      ? ""
      : ` · moved to ${issue.status} ${issue.moved_at}${issue.moved_by === null ? "" : ` by ${actorLabel(issue.moved_by, agents?.titles)}`}`;
  return (
    `- ${issue.key} [${issue.status}] ${issue.title} · ${issue.project}` +
    (issue.assignee === null ? "" : ` · ${issue.assignee}`) +
    (issue.claim === null ? "" : ` · claimed by ${claimText(issue.claim, agents)}`) +
    (advances.length === 0 ? "" : ` · advances ${advances.map(advanceText).join(", ")}`) +
    moved +
    ` · changed ${issue.changed_at}`
  );
}

function priorityFaultLines(
  heading: string,
  fault: {
    readonly count: number;
    readonly issues: readonly PriorityIssue[] | null | undefined;
    readonly by: Readonly<Record<string, number>> | null | undefined;
  },
  agents: LiveAgents | undefined
): string[] {
  if (fault.count === 0) return [`${heading}: none`];
  const by = Object.entries(fault.by ?? {})
    .sort(([a, countA], [b, countB]) => countB - countA || a.localeCompare(b))
    .map(([name, count]) => `${name} ${count}`);
  const issues = fault.issues ?? [];
  const showing = issues.length < fault.count ? `; showing the newest ${issues.length}` : "";
  return [
    `${heading} (${fault.count}${by.length === 0 ? "" : `: ${by.join(", ")}`}${showing}):`,
    ...issues.map((issue) => priorityIssueLine(issue, agents)),
  ];
}

function formatPriorities(response: PrioritiesV2, agents: LiveAgents | undefined): string {
  const priorities = response.items ?? [];
  const backlog = response.priority_work_parked;
  const unplaced = response.work_under_no_priority;
  if (response.empty !== undefined) return response.empty;
  return [
    `${priorities.length} ${priorities.length === 1 ? "priority" : "priorities"}.`,
    ...priorities.flatMap((priority) => [
      `${priority.id} · ${priority.title} · owner ${priority.owner === "" ? "nobody" : priority.owner}`,
      `  ${priorityWorkLine(priority.work)}`,
    ]),
    "",
    ...priorityFaultLines(
      "Work under no priority",
      { count: unplaced.count, issues: unplaced.issues, by: unplaced.by_project },
      agents
    ),
    "",
    ...priorityFaultLines(
      "Priority work in backlog or icebox",
      { count: backlog.count, issues: backlog.issues, by: backlog.by_priority },
      agents
    ),
  ].join("\n");
}

export async function prioritiesCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const projects = optionalStringArray(args, "project") ?? [];
  const response = await client.priorities(projects);
  const faulted = [
    ...(response.work_under_no_priority.issues ?? []),
    ...(response.priority_work_parked.issues ?? []),
  ];
  const holders = sessionsOf(...faulted.map((row) => row.claim?.actor));
  const agents = await liveAgents(
    client,
    holders.length === 0 ? [] : [...holders, ...sessionsOf(...faulted.map((row) => row.moved_by))]
  );
  return {
    text: formatPriorities(response, agents),
    details: {
      priorities: (response.items ?? []).map((priority) => priority.id),
      work_under_no_priority: response.work_under_no_priority.count,
      priority_work_parked: response.priority_work_parked.count,
      ...(projects.length === 0 ? {} : { project: projects }),
    },
  };
}
