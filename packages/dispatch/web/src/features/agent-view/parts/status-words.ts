import type { AgentStreamPlanStatus, AgentStreamToolStatus } from "@legion/contracts";

import type { AgentToolArtifact } from "../conversation";

/** A call's status as its header says it. */
export const TOOL_STATUS_WORDS: Readonly<Record<AgentStreamToolStatus, string>> = {
  completed: "completed",
  failed: "failed",
  in_progress: "in progress",
  incomplete: "incomplete",
  pending: "pending",
};

/** A to-do entry's status as the list says it. */
export const PLAN_STATUS_WORDS: Readonly<Record<AgentStreamPlanStatus, string>> = {
  abandoned: "abandoned",
  blocked: "blocked",
  completed: "completed",
  in_progress: "in progress",
  pending: "pending",
};

/** Whether a call's header is drawn as failed: where it started subagents the view knows, by
 *  theirs, since its header says how they stand in place of its own status; else by its own. */
export function headerFailed({
  status,
  subagents,
}: Pick<AgentToolArtifact, "status" | "subagents">): boolean {
  return subagents === undefined
    ? status === "failed"
    : subagents.some((subagent) => subagent.state === "failed");
}
