import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { DispatchQueryClient } from "../../api/query-client";
import type { Agent } from "../../api/types";
import { AgentRegistryViews, useAgentRows } from "./agent-registry";

/** One live session, as `GET /api/v1/agents` lists it. */
export function listed(
  sessionId: string,
  title: string,
  lastSeen = Date.now() - 3 * 60_000
): Agent {
  return {
    session_id: sessionId,
    state: "live",
    title,
    dir: "/w",
    host: "host",
    machine_id: "host",
    roles: [],
    capabilities: [],
    last_seen: lastSeen,
    open_asks: 0,
    last_activity: null,
  };
}

export function newClient(): QueryClient {
  return new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
}

export function renderWith(
  node: ReactNode,
  client = newClient()
): { client: QueryClient; view: RenderResult } {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentRegistryViews />
        {node}
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { client, view };
}

export function agentNode(container: HTMLElement, sessionId: string): HTMLElement {
  const node = container.querySelector<HTMLElement>(`[data-agent-name="${sessionId}"]`);
  if (node === null) {
    throw new Error(`no AgentName for ${sessionId}`);
  }
  return node;
}

export const LISTED_ID = "abcdef1234567890";

export function mark(container: HTMLElement, sessionId: string): HTMLElement {
  return within(agentNode(container, sessionId)).getByRole("img");
}

/** A reader of every session, while mounted: the Agents page, a picker that is open. */
export function FullListReader(): ReactNode {
  useAgentRows();
  return null;
}
