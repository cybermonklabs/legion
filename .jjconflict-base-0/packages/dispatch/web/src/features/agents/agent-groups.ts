import type { Agent, UserAgentStates } from "../../api/types";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import type { NeedsYouBySession } from "./ask-tally";
import { orderAgents } from "./logic/agent-order";

const ACTIVE_WITHIN_MS = 2 * 60_000;

export const QUIET_AFTER_MS = 10 * 60_000;

export type AgentGroup = "needs-you" | "active" | "idle" | "quiet";

export const AGENT_GROUPS: readonly AgentGroup[] = ["needs-you", "active", "idle", "quiet"];

export const AGENT_GROUP_LABELS: Record<AgentGroup, string> = {
  active: "Active",
  idle: "Idle",
  "needs-you": "Needs you",
  quiet: "Quiet",
};

export function agentGroup(
  agent: Agent,
  asksForYou: number,
  unreadReplies: number,
  now: number
): AgentGroup {
  if (asksForYou > 0 || unreadReplies > 0) {
    return "needs-you";
  }
  const active =
    agent.last_activity !== null &&
    isTimestamp(agent.last_activity) &&
    compareTimestamps(agent.last_activity, new Date(now - ACTIVE_WITHIN_MS).toISOString()) >= 0;
  if (active) {
    return "active";
  }
  return now - agent.last_seen < QUIET_AFTER_MS ? "idle" : "quiet";
}

export function groupAgents(
  agents: readonly Agent[],
  pinned: readonly string[],
  needsYou: NeedsYouBySession,
  states: UserAgentStates,
  now: number
): Record<AgentGroup, Agent[]> {
  const grouped: Record<AgentGroup, Agent[]> = {
    active: [],
    idle: [],
    "needs-you": [],
    quiet: [],
  };
  for (const agent of agents) {
    const unread = states[agent.session_id]?.unread_replies ?? 0;
    grouped[agentGroup(agent, needsYou.get(agent.session_id) ?? 0, unread, now)].push(agent);
  }
  for (const group of AGENT_GROUPS) {
    grouped[group] = orderAgents(grouped[group], pinned, needsYou);
  }
  return grouped;
}

export function everyGroupOpen(): Record<AgentGroup, boolean> {
  return { active: true, idle: true, "needs-you": true, quiet: true };
}

export const GROUP_FILTER_LABELS: ReadonlyMap<string, string> = new Map(
  Object.entries(AGENT_GROUP_LABELS)
);
