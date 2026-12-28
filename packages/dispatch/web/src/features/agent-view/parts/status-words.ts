import type { AgentStreamPlanStatus, AgentStreamToolStatus } from "@legion/contracts";

export const TOOL_STATUS_WORDS: Readonly<Record<AgentStreamToolStatus, string>> = {
  completed: "completed",
  failed: "failed",
  in_progress: "in progress",
  incomplete: "incomplete",
  pending: "pending",
};

export const PLAN_STATUS_WORDS: Readonly<Record<AgentStreamPlanStatus, string>> = {
  abandoned: "abandoned",
  blocked: "blocked",
  completed: "done",
  in_progress: "in progress",
  pending: "pending",
};
