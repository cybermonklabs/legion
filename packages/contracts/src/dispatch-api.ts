import type {
  IssueSteps as GeneratedIssueSteps,
  IssueTaskChildView,
  IssueTaskView,
  TaskCIFailure,
  TaskViewSlot,
} from "./dispatch-api.generated";

export type * from "./dispatch-api.generated";
export * from "./dispatch-api-asks";
export * from "./dispatch-api-comments";
export * from "./dispatch-api-constants";
export * from "./dispatch-api-core";
export * from "./dispatch-api-delivery";
export * from "./dispatch-api-documents";
export * from "./dispatch-api-events";
export * from "./dispatch-api-graph";
export * from "./dispatch-api-history";
export * from "./dispatch-api-history-absent";
export * from "./dispatch-api-inbox";
export type { IssueClaimLiveness } from "./dispatch-api-issues";
export * from "./dispatch-api-issues";
export * from "./dispatch-api-limits";
export * from "./dispatch-api-live";
export * from "./dispatch-api-messages";
export * from "./dispatch-api-refs";
export * from "./dispatch-api-requests";
export * from "./dispatch-api-search";
export * from "./dispatch-api-sessions";
export * from "./dispatch-api-targeted";
export * from "./dispatch-api-user";
export type { CreateGoingRequestInput, GoingRequest } from "./dispatch-api-v2";

type CompatibleTaskSlot = Omit<
  TaskViewSlot,
  "cancel_reason" | "child" | "role" | "serves" | "merge_occurrence"
> &
  Partial<Pick<TaskViewSlot, "cancel_reason" | "child" | "role" | "serves" | "merge_occurrence">>;

type TaskViewAttempt = IssueTaskView["attempts"][number];
type TaskViewLaunch = TaskViewAttempt["launches"][number];
type CompatibleTaskLaunch = Omit<TaskViewLaunch, "execution_model" | "ended_at"> & {
  execution_model?: string | null;
  ended_at?: string | null;
};
type TaskViewReportRow = TaskViewAttempt["reports"][number];
type CompatibleTaskReport = Omit<TaskViewReportRow, "rating" | "rating_reason"> & {
  rating?: number | null;
  rating_reason?: string | null;
};
type CompatibleTaskAttempt = Omit<TaskViewAttempt, "launches" | "reports"> & {
  launches: CompatibleTaskLaunch[];
  reports: CompatibleTaskReport[];
};

type TaskView = Omit<
  IssueTaskView,
  "tasks" | "attempts" | "ci_failures" | "children" | "parent"
> & {
  parent?: IssueTaskView["parent"];
  tasks: CompatibleTaskSlot[];
  attempts: CompatibleTaskAttempt[];
  ci_failures: (Omit<TaskCIFailure, "log_url"> & Partial<Pick<TaskCIFailure, "log_url">>)[];
  children?: (Pick<IssueTaskChildView, "task_key"> &
    Partial<Omit<IssueTaskChildView, "task_key" | "workflow" | "planning">> & {
      workflow: TaskView | null;
      planning?: IssuePlanningView | null;
    })[];
};

export interface IssuePlanningView {
  slot: CompatibleTaskSlot;
  attempts: TaskView["attempts"];
}

export type IssueSteps = Omit<GeneratedIssueSteps, "task_workflow" | "planning"> & {
  task_workflow?: TaskView;
  planning?: IssuePlanningView;
};

export function planningCustodyLabel({ slot, attempts }: IssuePlanningView): string {
  if (slot.cancelled) return "Cancelled";
  if (attempts.some((attempt) => attempt.id === slot.attempt && attempt.current)) {
    if (!slot.team_run) return "Held";
    return `Held by team ${[slot.team_project, slot.team_run].filter(Boolean).join(" ")}`;
  }
  if (slot.closed_at) return "Closed";
  return slot.ready ? "Ready" : "Unheld";
}
