import { type Mock, spyOn } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { http } from "msw";

import { api } from "../api/client";
import type { Agent, AgentStateRow } from "../api/types";
import { agentStatesQuery, chunkNames } from "../features/refs/agent-registry";
import { answerRequests } from "./network";

export function stateRow(agent: Agent): AgentStateRow {
  const unresponsive = agent.state === "unresponsive";
  return {
    capabilities: agent.capabilities,
    dir: agent.dir,
    host: agent.host,
    ...(agent.held_count === undefined ? {} : { held_count: agent.held_count }),
    held_reason: agent.held_reason,
    last_seen: unresponsive ? agent.last_seen : null,
    machine_id: agent.machine_id,
    ...(agent.machine_label === undefined ? {} : { machine_label: agent.machine_label }),
    roles: agent.roles,
    session_id: agent.session_id,
    state: unresponsive ? "unresponsive" : "live",
    title: agent.title,
  };
}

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

export function statesOf(
  agents: readonly Agent[] | (() => readonly Agent[])
): (sessions: readonly string[], roles: readonly string[]) => Promise<AgentStateRow[]> {
  return async (sessions, roles) =>
    statesAnswer(typeof agents === "function" ? agents() : agents, sessions, roles);
}

export interface RegistrySpies {
  readonly listAgents: Mock<typeof api.listAgents>;
  readonly listAgentStates: Mock<typeof api.listAgentStates>;
}

export type ListenerAnswer = Agent[] | (() => Agent[]) | Promise<Agent[]> | Error;

export function answerRegistry(answer: ListenerAnswer, spies?: RegistrySpies): RegistrySpies {
  const listAgents = spies?.listAgents ?? spyOn(api, "listAgents");
  const listAgentStates = spies?.listAgentStates ?? spyOn(api, "listAgentStates");
  const listed = async (): Promise<Agent[]> => {
    if (answer instanceof Error) throw answer;
    return typeof answer === "function" ? answer() : answer;
  };
  listAgents.mockImplementation(listed);
  listAgentStates.mockImplementation(async (sessions, roles) =>
    statesAnswer(await listed(), sessions, roles)
  );
  return { listAgentStates, listAgents };
}

export function seedChunk(
  client: QueryClient,
  values: readonly string[],
  agents: readonly Agent[],
  options?: { readonly updatedAt?: number }
): void {
  const { roles, sessions } = chunkNames(values);
  client.setQueryData(
    agentStatesQuery(values).queryKey,
    statesAnswer(agents, sessions, roles),
    options
  );
}

export function answerStatesRequests(agents: readonly Agent[]): void {
  answerRequests(
    http.get("/api/v1/agents/states", ({ request }) => {
      const query = new URL(request.url).searchParams;
      const items = statesAnswer(agents, query.getAll("id"), query.getAll("role"));
      return Response.json({ items, limit: 100, offset: 0, total: items.length });
    })
  );
}
