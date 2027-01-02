import { type Mock, spyOn } from "bun:test";
import type { Agent, AgentStateRow } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { http } from "msw";
import { type AgentStatesRead, api, statesOfList } from "../api/client";
import { agentStatesQuery, chunkNames } from "../features/refs/agent-registry";
import { answerRequests } from "./network";

export function statesOf(
  agents: readonly Agent[] | (() => readonly Agent[]),
  absenceUnknown: () => boolean = () => false
): (sessions: readonly string[], roles: readonly string[]) => Promise<AgentStatesRead> {
  return async (sessions, roles) => ({
    absenceUnknown: absenceUnknown(),
    rows: statesOfList(typeof agents === "function" ? agents() : agents, sessions, roles),
  });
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
  listAgentStates.mockImplementation(async (sessions, roles) => ({
    absenceUnknown: false,
    rows: statesOfList(await listed(), sessions, roles),
  }));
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
    { absenceUnknown: false, rows: statesOfList(agents, sessions, roles) },
    options
  );
}

export function answerStatesRequests(
  agents: readonly Agent[],
  held?: Promise<void>
): { readonly named: Set<string> } {
  const named = new Set<string>();
  answerRequests(
    http.get("/api/v2/agents/states", async ({ request }) => {
      const query = new URL(request.url).searchParams;
      for (const id of query.getAll("id")) named.add(id);
      await held;
      const items = statesOfList(agents, query.getAll("id"), query.getAll("role"));
      return Response.json({ items, limit: 100, offset: 0, total: items.length });
    })
  );
  return { named };
}
