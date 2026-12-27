import { type Mock, spyOn } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { http } from "msw";

import { api, statesOfList } from "../api/client";
import type { Agent, AgentStateRow } from "../api/types";
import { agentStatesQuery, chunkNames } from "../features/refs/agent-registry";
import { answerRequests } from "./network";

// The mocks answer a states read with the client's own full-list conversion, so a test's rows
// follow what the real fallback returns; client.test.ts pins that conversion with literal rows.
export function statesOf(
  agents: readonly Agent[] | (() => readonly Agent[])
): (sessions: readonly string[], roles: readonly string[]) => Promise<AgentStateRow[]> {
  return async (sessions, roles) =>
    statesOfList(typeof agents === "function" ? agents() : agents, sessions, roles);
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
    statesOfList(await listed(), sessions, roles)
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
    statesOfList(agents, sessions, roles),
    options
  );
}

export function answerStatesRequests(agents: readonly Agent[]): void {
  answerRequests(
    http.get("/api/v1/agents/states", ({ request }) => {
      const query = new URL(request.url).searchParams;
      const items = statesOfList(agents, query.getAll("id"), query.getAll("role"));
      return Response.json({ items, limit: 100, offset: 0, total: items.length });
    })
  );
}
