import type {
  AgentStreamPlan,
  AgentStreamPlanEntry,
  AgentStreamPlanStatus,
  AgentStreamSubagent,
  AgentStreamSubagentState,
} from "@legion/contracts";
import { agentStreamSubagentEnded } from "@legion/contracts/agent-stream-tools";

import type { AgentStreamSubagentsFrame } from "./conversation";

/** A subagent's state as the view says it, the same word wherever it shows: in the activity
 *  pane, in a pill's list, in the row of the call that started it and on its own page. */
export const SUBAGENT_STATE_WORDS: Readonly<Record<AgentStreamSubagentState, string>> = {
  completed: "done",
  failed: "failed",
  incomplete: "incomplete",
  pending: "pending",
  running: "running",
};

/** The entry the list works on now: the first in progress, else the first pending. A blocked
 *  entry waits on something else, so it is never the current one. */
export function currentPlanEntry(plan: AgentStreamPlan): AgentStreamPlanEntry | undefined {
  return (
    plan.entries.find((entry) => entry.status === "in_progress") ??
    plan.entries.find((entry) => entry.status === "pending")
  );
}

/** How far the list is: its entries counted, which leave out an abandoned one, and how many of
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

/** The list's progress as its pill and the pane's header say it: "1/4 done". */
export function progressWords(plan: AgentStreamPlan): string {
  const { counted, done } = planProgress(plan);
  return `${done}/${counted} done`;
}

/** Where an entry stands in the pinned list: in progress first, closed last. */
const PINNED_ORDER: Readonly<Record<AgentStreamPlanStatus, number>> = {
  abandoned: 2,
  blocked: 1,
  completed: 2,
  in_progress: 0,
  pending: 1,
};

/** The list as it is pinned: the entries in progress first, then those still to do, then those
 *  completed or abandoned, each group in the list's own order. */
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

/** The subagents the `subagents` frame holds, as the pins list them: those still at work, then
 *  those that have stopped, each in the frame's order. */
export function pinnedSubagents(subagents: readonly AgentStreamSubagent[]): {
  readonly running: readonly AgentStreamSubagent[];
  readonly finished: readonly AgentStreamSubagent[];
} {
  return {
    finished: subagents.filter((subagent) => agentStreamSubagentEnded(subagent.state)),
    running: subagents.filter((subagent) => !agentStreamSubagentEnded(subagent.state)),
  };
}

/** How many subagents the frame counts, those it left out included, and how many of them run:
 *  those it lists as running, not those still pending, and those it left out with no recorded
 *  end, which the frame says to count as running (`runningOmitted`). */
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
