import { type Mock, spyOn } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";

import { api, isAgentListRefilling } from "../api/client";
import type { Agent, AgentStateRow } from "../api/types";
import { agentStatesQuery, chunkNames } from "../features/refs/agent-registry";
import { type ServedListViews, serveListViews } from "./live-socket-harness";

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

/** What Dispatch answers a states read naming `sessions` and `roles` over a listener that lists
 *  `listed`: each session named by id and each holder of a named role, once, ordered by id. */
function statesAnswer(
  listed: readonly Agent[],
  sessions: readonly string[],
  roles: readonly string[]
): AgentStateRow[] {
  return listed
    .filter(
      (agent) =>
        sessions.includes(agent.session_id) ||
        (agent.roles ?? []).some((role) => roles.includes(role))
    )
    .sort((left, right) => (left.session_id < right.session_id ? -1 : 1))
    .map(stateRow);
}

/** The two registry reads a test spies: the full list and the states of a page's names. */
export interface RegistrySpies {
  readonly listAgents: Mock<typeof api.listAgents>;
  readonly listAgentStates: Mock<typeof api.listAgentStates>;
  readonly views: ServedListViews;
}

/** What a listener lists for `answerRegistry`: its sessions, the list a function gives at each
 *  read, a read that has not answered (a promise), or the Error both reads fail with. */
export type ListenerAnswer = Agent[] | (() => Agent[]) | Promise<Agent[]> | Error;

/** Serve roster frames and spy on the routes separately. An unexpected route call is not answered
 *  with the frame's data: it reaches the network unless the test explicitly supplies a fallback. */
export function answerRegistry(answer: ListenerAnswer): RegistrySpies {
  const views = serveRegistry(answer);
  const listAgents = spyOn(api, "listAgents");
  const listAgentStates = spyOn(api, "listAgentStates");
  return { listAgentStates, listAgents, views };
}

/** The listener answer behind scoped and all-session views, without replacing an HTTP read. */
export function serveRegistry(answer: ListenerAnswer): ServedListViews {
  const views = serveListViews();
  if (answer instanceof Error) {
    views.agents.listener(isAgentListRefilling(answer) ? "refilling" : "unreachable");
  } else if (answer instanceof Promise) {
    views.agents.hold();
    void answer.then(
      async (rows) => {
        views.agents.listener("answered");
        views.agents.serve(rows);
        await views.agents.release();
      },
      async (error: unknown) => {
        views.agents.listener(isAgentListRefilling(error) ? "refilling" : "unreachable");
        await views.agents.release();
      }
    );
  } else {
    views.agents.listener("answered");
    views.agents.serve(answer);
  }
  return views;
}

/** Seed a chunk's last projected answer before mounting a reader. The next view snapshot or
 *  delta replaces it, using the chunk's own sessions and roles. */
export function seedChunk(
  client: QueryClient,
  values: readonly string[],
  agents: readonly Agent[],
  options?: { readonly updatedAt?: number }
): void {
  const { roles, sessions } = chunkNames(values);
  client.setQueryData(
    agentStatesQuery(values).queryKey,
    { complete: true, rows: statesAnswer(agents, sessions, roles) },
    options
  );
}
