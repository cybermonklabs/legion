import type { Agent, AgentsLiveBody, AgentsLiveView } from "@legion/contracts";

/** State rows and seen maps for the listener answer and the requested scope. A view of every
 *  session holds at most its first `bound` rows, and its `total` counts them all. */
export function agentsLiveBody(
  listed: readonly Agent[],
  view: AgentsLiveView = { kind: "agents", all: true, seen: true },
  status: Pick<AgentsLiveBody, "complete" | "listener"> = { complete: true, listener: "answered" },
  bound = Number.POSITIVE_INFINITY
): AgentsLiveBody {
  const query = "query" in view ? new URLSearchParams(view.query) : undefined;
  const ids = new Set(query?.getAll("id"));
  const roles = new Set(query?.getAll("role"));
  const scope = listed.filter(
    (agent) =>
      query === undefined ||
      ids.has(agent.session_id) ||
      agent.roles?.some((role) => roles.has(role))
  );
  scope.sort((a, b) => (a.session_id < b.session_id ? -1 : a.session_id > b.session_id ? 1 : 0));
  const selected = query === undefined ? scope.slice(0, bound) : scope;
  return {
    ...status,
    agents: selected.map((agent) => ({
      capabilities: agent.capabilities,
      dir: agent.dir,
      host: agent.host,
      last_seen: agent.state === "unresponsive" ? agent.last_seen : null,
      machine_id: agent.machine_id,
      roles: agent.roles,
      session_id: agent.session_id,
      state: agent.state === "unresponsive" ? "unresponsive" : "live",
      title: agent.title,
    })),
    total: scope.length,
    last_seen: view.seen
      ? Object.fromEntries(selected.map((row) => [row.session_id, row.last_seen]))
      : {},
    last_activity: view.seen
      ? Object.fromEntries(
          selected.flatMap((row) =>
            row.last_activity === null ? [] : [[row.session_id, row.last_activity]]
          )
        )
      : {},
    open_asks: view.seen
      ? Object.fromEntries(selected.map((row) => [row.session_id, row.open_asks]))
      : {},
    tmux_place: view.seen
      ? Object.fromEntries(
          selected.flatMap((row) =>
            row.tmux_place === undefined ? [] : [[row.session_id, row.tmux_place]]
          )
        )
      : {},
  };
}
