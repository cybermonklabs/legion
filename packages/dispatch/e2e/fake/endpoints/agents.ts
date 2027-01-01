import type { AgentStateRow } from "../../../web/src/api/types";
import { type Endpoint, getEndpoint, singleQuery, UnmodelledQuery } from "../endpoint";
import type { AgentSession, World } from "../world";

const PAGE_LIMIT = 100;

function namedAgents(ids: readonly string[], roles: readonly string[]): void {
  const named = [...ids, ...roles];
  if (named.length === 0 || named.some((entry) => entry === "")) {
    throw new UnmodelledQuery("expected a nonempty agent id or role");
  }
}

function pageOf<Row>(items: readonly Row[], limit = PAGE_LIMIT) {
  return { items: items.slice(0, limit), limit, offset: 0, total: items.length };
}

function absenceOf(world: World): { absence_unknown?: true } {
  return world.absenceUnknown ? { absence_unknown: true } : {};
}

function newestSeenFirst(world: World): AgentSession[] {
  return [...world.agentSessions].sort(
    (left, right) =>
      right.last_seen - left.last_seen || left.session_id.localeCompare(right.session_id)
  );
}

export const agentEndpoints: readonly Endpoint[] = [
  getEndpoint("/api/v1/agents", newestSeenFirst),
  getEndpoint(
    "/api/v2/agents",
    (world, ask) => ({
      ...pageOf(newestSeenFirst(world), Number(singleQuery(ask, "limit") ?? PAGE_LIMIT)),
      ...absenceOf(world),
    }),
    ["limit"]
  ),
  getEndpoint("/api/v1/me/asks/by-session", (world) => ({ sessions: [...world.asksBySession] })),
  getEndpoint(
    "/api/v1/agents/pods",
    (world, ask) => {
      const ids = ask.query.getAll("id");
      namedAgents(ids, []);
      const wanted = new Set(ids);
      const items = world.pods
        .filter((pod) => wanted.has(pod.session_id))
        .sort((left, right) => left.session_id.localeCompare(right.session_id));
      return pageOf(items);
    },
    ["id"]
  ),
];

function stateOf(session: AgentSession): AgentStateRow {
  return {
    capabilities: session.capabilities,
    dir: session.dir,
    ...(session.from_record === undefined ? {} : { from_record: session.from_record }),
    host: session.host,
    last_seen: session.state === "live" ? null : session.last_seen,
    machine_id: session.machine_id,
    ...(session.machine_label === undefined ? {} : { machine_label: session.machine_label }),
    roles: session.roles,
    session_id: session.session_id,
    state: session.state,
    title: session.title,
  };
}

export const agentStates = getEndpoint(
  "/api/v1/agents/states",
  (world, ask) => {
    const requestedIds = ask.query.getAll("id");
    const requestedRoles = ask.query.getAll("role");
    namedAgents(requestedIds, requestedRoles);
    const ids = new Set(requestedIds);
    const roles = new Set(requestedRoles);
    const items = world.agentSessions
      .filter(
        (session) => ids.has(session.session_id) || session.roles?.some((role) => roles.has(role))
      )
      .sort((left, right) => left.session_id.localeCompare(right.session_id))
      .map(stateOf);
    return { ...pageOf(items), ...absenceOf(world) };
  },
  ["id", "role"]
);
