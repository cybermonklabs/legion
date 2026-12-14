import type { Agent, UserAgentStates } from "../../api/types";
import { definePeriod } from "../../lib/periods";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import type { NeedsYouBySession } from "./ask-tally";
import { orderAgents } from "./logic/agent-order";

/** Dispatch activity this recent is a session someone is working with right now. */
const ACTIVE_WITHIN_MS = 2 * 60_000;

/** Past this much silence from the registry the session is Quiet. It is the ten minutes the
 *  Agents page has always folded `Inactive` on, which it takes from here, so one session does
 *  not sit in two groups' worth of rules. */
export const QUIET_AFTER_MS = 10 * 60_000;
const agentQuietAfter = definePeriod("agentQuietAfter", QUIET_AFTER_MS, {
  inertOnRealClock: false,
});

/**
 * Which of the four groups a session's row belongs in.
 *
 * `quiet` is not today's `Inactive` fold: that one holds every session unseen for ten minutes
 * whatever it is owed, while a session with an open ask for the viewer is `needs-you` however
 * long it has been silent.
 */
export type AgentGroup = "needs-you" | "active" | "idle" | "quiet";

/** The four groups in the order a person reads them, which is also the order `agentGroup` tries
 *  their tests in. The Agents page draws its groups in this order (INFRA-812, R7). */
export const AGENT_GROUPS: readonly AgentGroup[] = ["needs-you", "active", "idle", "quiet"];

/** What each group is called wherever it is shown: the Agents page's group headings and the
 *  group filter's options. */
export const AGENT_GROUP_LABELS: Record<AgentGroup, string> = {
  active: "Active",
  idle: "Idle",
  "needs-you": "Needs you",
  quiet: "Quiet",
};

/**
 * The group one session's row belongs in, from that row alone.
 *
 * The four tests overlap, so the answer is the first that matches, in this order: an ask whose
 * turn is the viewer's or a reply they have not read (`needs-you`); Dispatch activity inside two
 * minutes (`active`); otherwise heard from by the registry inside ten minutes (`idle`, which is
 * where a session Dispatch has never heard from sits, since its `last_activity` is null); and a
 * session unseen for ten minutes (`quiet`).
 *
 * `asksForYou` is this session's asks waiting on the viewer, from the by-session count read, and
 * `unreadReplies` its unread replies to them; `now` is an argument rather than `Date.now()` so a
 * caller's clock decides and a test is deterministic. A pin lifts no row out of its group here: a
 * pinned session is in the group its own row earns.
 */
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
    // A timestamp the comparison would throw on is read as no activity rather than taking a
    // whole list of rows down with it.
    isTimestamp(agent.last_activity) &&
    compareTimestamps(agent.last_activity, new Date(now - ACTIVE_WITHIN_MS).toISOString()) >= 0;
  if (active) {
    return "active";
  }
  return !agentQuietAfter.reached(now - agent.last_seen) ? "idle" : "quiet";
}

/**
 * Every listed session in its group (`agent-groups.ts`), each group in `orderAgents` order. The
 * pin orders a group's rows and no longer moves a row between groups (INFRA-812's D3): a pinned
 * session Dispatch has not heard from for ten minutes is first among the Quiet rows, not lifted
 * out of them.
 */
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

/** Every group open, which is how each load finds them and what a search goes back to. A fresh
 *  object each time, because it becomes state the toggles then change. */
export function everyGroupOpen(): Record<AgentGroup, boolean> {
  return { active: true, idle: true, "needs-you": true, quiet: true };
}

/** The group filter's option labels: the control hands its values over as strings, and a string
 *  that names no group has no label. */
export const GROUP_FILTER_LABELS: ReadonlyMap<string, string> = new Map(
  Object.entries(AGENT_GROUP_LABELS)
);
