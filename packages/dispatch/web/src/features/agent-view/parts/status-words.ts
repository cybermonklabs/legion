import type { AgentStreamPlanStatus, AgentStreamToolStatus } from "@legion/contracts";

/** A call's status as its header says it. */
export const TOOL_STATUS_WORDS: Readonly<Record<AgentStreamToolStatus, string>> = {
  completed: "completed",
  failed: "failed",
  in_progress: "in progress",
  incomplete: "incomplete",
  pending: "pending",
};

/** A to-do entry's status as the pinned list and a to-do row in the transcript say it. */
export const PLAN_STATUS_WORDS: Readonly<Record<AgentStreamPlanStatus, string>> = {
  abandoned: "abandoned",
  blocked: "blocked",
  completed: "done",
  in_progress: "in progress",
  pending: "pending",
};
