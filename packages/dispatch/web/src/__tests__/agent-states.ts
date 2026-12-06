import type { Agent, AgentStateRow } from "../api/types";

/** The row `GET /api/v1/agents/states` answers for a session the full list lists as `agent`: the
 *  same facts but `open_asks`, `last_activity` and `tmux_place`, which it does not carry, and a
 *  `last_seen` only for an unresponsive session, as the server writes it. */
export function stateRow(agent: Agent): AgentStateRow {
  const unresponsive = agent.state === "unresponsive";
  return {
    capabilities: agent.capabilities,
    dir: agent.dir,
    host: agent.host,
    last_seen: unresponsive ? agent.last_seen : null,
    machine_id: agent.machine_id,
    roles: agent.roles,
    session_id: agent.session_id,
    state: unresponsive ? "unresponsive" : "live",
    title: agent.title,
  };
}

/**
 * `api.listAgentStates` as Dispatch answers it over a listener that lists `agents` (or the list
 * `agents()` gives at each read): each session a read names by id and each holder of a role it
 * names, once, ordered by session id. A test spies the read with it, so a page's states readers
 * read the sessions the test lists as a full list would: `spyOn(api, "listAgentStates")
 * .mockImplementation(statesOf([...]))`.
 */
export function statesOf(
  agents: readonly Agent[] | (() => readonly Agent[])
): (sessions: readonly string[], roles: readonly string[]) => Promise<AgentStateRow[]> {
  return async (sessions, roles) => {
    const listed = typeof agents === "function" ? agents() : agents;
    return listed
      .filter(
        (agent) =>
          sessions.includes(agent.session_id) ||
          (agent.roles ?? []).some((role) => roles.includes(role))
      )
      .sort((left, right) => (left.session_id < right.session_id ? -1 : 1))
      .map(stateRow);
  };
}
