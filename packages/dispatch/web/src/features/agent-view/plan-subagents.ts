import {
  type AgentStreamPlan,
  type AgentStreamPlanEntry,
  type AgentStreamSubagent,
  type AgentStreamSubagentState,
  agentStreamSubagentEnded,
} from "@legion/contracts";

/** A subagent's state as the view says it: on its card, in the pinned bar, and in the header of
 *  the call that started it. */
export const SUBAGENT_STATE_WORDS: Readonly<Record<AgentStreamSubagentState, string>> = {
  completed: "completed",
  failed: "failed",
  incomplete: "incomplete",
  pending: "pending",
  running: "running",
};

/** The order a call's subagents' states are counted in: those still at work first. */
const CHILD_STATE_ORDER = ["running", "pending", "failed", "incomplete", "completed"] as const;

/** How the subagents a call started stand, in words: one child's state, or how many stand in
 *  each state. The call's own status says only that it handed the work on. */
export function childStates(subagents: readonly AgentStreamSubagent[]): string {
  const [only] = subagents;
  if (subagents.length === 1 && only !== undefined) return SUBAGENT_STATE_WORDS[only.state];
  return CHILD_STATE_ORDER.flatMap((state) => {
    const count = subagents.filter((subagent) => subagent.state === state).length;
    return count === 0 ? [] : [`${count} ${SUBAGENT_STATE_WORDS[state]}`];
  }).join(" · ");
}

/** Whether `plan` stays pinned above the composer: while an entry is pending, in progress or
 *  blocked. Once every entry is completed or abandoned, or the list is empty, it stays only as
 *  the card in its turn. */
export function planStaysPinned(plan: AgentStreamPlan | undefined): plan is AgentStreamPlan {
  return (
    plan?.entries.some(
      (entry) =>
        entry.status === "pending" || entry.status === "in_progress" || entry.status === "blocked"
    ) === true
  );
}

/** The entry the plan works on now: the first in progress, else the first blocked, else the
 *  first pending. */
export function currentPlanEntry(plan: AgentStreamPlan): AgentStreamPlanEntry | undefined {
  return (
    plan.entries.find((entry) => entry.status === "in_progress") ??
    plan.entries.find((entry) => entry.status === "blocked") ??
    plan.entries.find((entry) => entry.status === "pending")
  );
}

/** How far the plan is: its entries counted, which leave out an abandoned one, and how many of
 *  those are completed. */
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

/** The subagents that have not stopped, by their runtime's records, in the frame's order. */
export function runningSubagents(
  subagents: readonly AgentStreamSubagent[] | undefined
): AgentStreamSubagent[] {
  return subagents?.filter((subagent) => !agentStreamSubagentEnded(subagent.state)) ?? [];
}

/**
 * How many running subagents a `subagents` frame left out: the count it sends
 * (`runningOmitted`), since a child left out while it ran stays out after the frame's other
 * children end. A frame from an older publisher sends none; it left out stopped children before
 * any that runs (`capAgentStreamSubagents`), so while it still holds a stopped child, every child
 * it left out had stopped, and a frame that holds only running children may have left out running
 * ones, as many as `omitted` counts.
 */
export function runningLeftOut(
  subagents: readonly AgentStreamSubagent[],
  omitted: number | undefined,
  runningOmitted?: number
): number {
  if (runningOmitted !== undefined) return runningOmitted;
  if (omitted === undefined) return 0;
  return subagents.some((subagent) => agentStreamSubagentEnded(subagent.state)) ? 0 : omitted;
}
