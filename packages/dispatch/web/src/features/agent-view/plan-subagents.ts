import type {
  AgentStreamPlan,
  AgentStreamPlanEntry,
  AgentStreamPlanStatus,
  AgentStreamSubagent,
  AgentStreamSubagentState,
} from "@legion/contracts";
import { agentStreamSubagentEnded } from "@legion/contracts/agent-stream-tools";

import type { AgentStreamSubagentsFrame } from "./conversation";

export const SUBAGENT_STATE_WORDS: Readonly<Record<AgentStreamSubagentState, string>> = {
  completed: "done",
  failed: "failed",
  incomplete: "incomplete",
  pending: "pending",
  running: "running",
};

export function currentPlanEntry(plan: AgentStreamPlan): AgentStreamPlanEntry | undefined {
  return (
    plan.entries.find((entry) => entry.status === "in_progress") ??
    plan.entries.find((entry) => entry.status === "pending")
  );
}

export function planProgress(plan: AgentStreamPlan): {
  readonly counted: number;
  readonly done: number;
} {
  const counted = plan.entries.filter((entry) => entry.status !== "abandoned");
  return {
    counted: counted.length,
    done: counted.filter((entry) => entry.status === "completed").length,
  };
}

export function progressWords(plan: AgentStreamPlan): string {
  const { counted, done } = planProgress(plan);
  return `${done}/${counted} done`;
}

const PINNED_ORDER: Readonly<Record<AgentStreamPlanStatus, number>> = {
  abandoned: 2,
  blocked: 1,
  completed: 2,
  in_progress: 0,
  pending: 1,
};

export function pinnedPlan(plan: AgentStreamPlan): AgentStreamPlan {
  const entries = plan.entries
    .map((entry, index) => ({ entry, index }))
    .sort(
      (left, right) =>
        PINNED_ORDER[left.entry.status] - PINNED_ORDER[right.entry.status] ||
        left.index - right.index
    )
    .map(({ entry }) => entry);
  return { ...plan, entries };
}

export function pinnedSubagents(subagents: readonly AgentStreamSubagent[]): {
  readonly running: readonly AgentStreamSubagent[];
  readonly finished: readonly AgentStreamSubagent[];
} {
  return {
    finished: subagents.filter((subagent) => agentStreamSubagentEnded(subagent.state)),
    running: subagents.filter((subagent) => !agentStreamSubagentEnded(subagent.state)),
  };
}

export function subagentCounts(
  frame: Pick<AgentStreamSubagentsFrame, "omitted" | "runningOmitted" | "subagents">
): { readonly total: number; readonly running: number } {
  return {
    running:
      frame.subagents.filter((subagent) => subagent.state === "running").length +
      (frame.runningOmitted ?? 0),
    total: frame.subagents.length + (frame.omitted ?? 0),
  };
}

export function subagentsWords(counts: {
  readonly total: number;
  readonly running: number;
}): string {
  return `${counts.total} ${counts.total === 1 ? "subagent" : "subagents"} · ${counts.running} running`;
}
