import type {
  AgentStreamPlanEntry,
  AgentStreamPlanFrame,
  AgentStreamPlanStatus,
  AgentStreamSubagent,
  AgentStreamSubagentState,
  AgentStreamSubagentsFrame,
} from "@legion/contracts";
import { agentStreamSubagentEnded } from "@legion/contracts/agent-stream";

export interface Activity {
  readonly plan?: AgentStreamPlanFrame | undefined;
  readonly subagents?: AgentStreamSubagentsFrame | undefined;
}

export function hasPlan(plan: Activity["plan"]): plan is AgentStreamPlanFrame {
  return plan !== undefined && plan.entries.length > 0;
}

export function hasSubagents(
  subagents: Activity["subagents"]
): subagents is AgentStreamSubagentsFrame {
  return subagents !== undefined && subagents.subagents.length > 0;
}

const OPEN_FIRST: Readonly<Record<AgentStreamPlanStatus, number>> = {
  abandoned: 2,
  blocked: 1,
  completed: 2,
  in_progress: 0,
  pending: 1,
};

export function openEntriesFirst(
  entries: readonly AgentStreamPlanEntry[]
): readonly AgentStreamPlanEntry[] {
  return [...entries].sort((left, right) => OPEN_FIRST[left.status] - OPEN_FIRST[right.status]);
}

export function currentEntry({ entries }: AgentStreamPlanFrame): AgentStreamPlanEntry | undefined {
  return (
    entries.find((entry) => entry.status === "in_progress") ??
    entries.find((entry) => entry.status === "pending")
  );
}

export function planCount({ entries }: AgentStreamPlanFrame): {
  readonly done: number;
  readonly total: number;
} {
  const counted = entries.filter((entry) => entry.status !== "abandoned");
  return {
    done: counted.filter((entry) => entry.status === "completed").length,
    total: counted.length,
  };
}

export function planTally(plan: AgentStreamPlanFrame): {
  readonly count: string;
  readonly unit: string;
} {
  const { done, total } = planCount(plan);
  return total === 0
    ? { count: `${plan.entries.length}`, unit: "dropped" }
    : { count: `${done}/${total}`, unit: "done" };
}

export function planWords(plan: AgentStreamPlanFrame): string {
  const { count, unit } = planTally(plan);
  return `${count} ${unit}`;
}

function countIn({ subagents }: AgentStreamSubagentsFrame, wanted: AgentStreamSubagentState) {
  return `${subagents.filter(({ state }) => state === wanted).length} ${wanted}`;
}

export function runningWords(frame: AgentStreamSubagentsFrame): string {
  return countIn(frame, "running");
}

export function failedWords(frame: AgentStreamSubagentsFrame): string {
  return countIn(frame, "failed");
}

export function subagentCountWords(frame: AgentStreamSubagentsFrame): string {
  const total = frame.subagents.length + (frame.omitted ?? 0);
  return `${total} ${total === 1 ? "subagent" : "subagents"}`;
}

const TELLING_STATES: readonly AgentStreamSubagentState[] = [
  "running",
  "failed",
  "pending",
  "incomplete",
];

export function tellingState({ subagents }: AgentStreamSubagentsFrame): AgentStreamSubagentState {
  return (
    TELLING_STATES.find((state) => subagents.some((subagent) => subagent.state === state)) ??
    "completed"
  );
}

export function splitSubagents(subagents: readonly AgentStreamSubagent[]): {
  readonly finished: readonly AgentStreamSubagent[];
  readonly unfinished: readonly AgentStreamSubagent[];
} {
  return {
    finished: subagents.filter(agentStreamSubagentEnded),
    unfinished: [
      ...subagents.filter(({ state }) => state === "running"),
      ...subagents.filter(({ state }) => state === "pending"),
    ],
  };
}

export function withEndedOf(
  open: AgentStreamSubagentsFrame,
  next: AgentStreamSubagentsFrame
): AgentStreamSubagentsFrame {
  const listed = new Set(next.subagents.map(({ id }) => id));
  const left = open.subagents.filter(
    (subagent) => agentStreamSubagentEnded(subagent) && !listed.has(subagent.id)
  );
  return left.length === 0 ? next : { ...next, subagents: [...left, ...next.subagents] };
}

export function spanWords(
  startedAt: number | undefined,
  until: number | undefined
): string | undefined {
  if (startedAt === undefined || until === undefined) return undefined;
  const seconds = Math.max(0, Math.floor((until - startedAt) / 1_000));
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  return minutes < 60 ? `${minutes}m` : `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
}

export function ranWords(
  subagent: Pick<AgentStreamSubagent, "endedAt" | "startedAt" | "state">,
  now: number
): string | undefined {
  return spanWords(
    subagent.startedAt,
    subagent.endedAt ?? (agentStreamSubagentEnded(subagent) ? undefined : now)
  );
}
