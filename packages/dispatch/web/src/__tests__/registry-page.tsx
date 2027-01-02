import { jest, spyOn } from "bun:test";
import type { Agent } from "@legion/contracts";
import { environmentManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { type ReactNode, StrictMode } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";
import { api } from "../api/client";
import { AgentRegistryPoller } from "../features/refs/agent-registry";
import { realClock, tick } from "./fake-clock";
import { statesOf } from "./registry-states";

export const NOW = Date.parse("2026-12-06T12:00:00Z");

export function session(sessionId: string, overrides: Partial<Agent> = {}): Agent {
  return {
    capabilities: ["steer"],
    dir: "/w",
    host: "host",
    last_activity: null,
    last_seen: NOW - 3 * 60_000,
    machine_id: "host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "live",
    title: `Title of ${sessionId}`,
    ...overrides,
  };
}

export interface StatesRead {
  readonly at: number;
  readonly roles: readonly string[];
  readonly sessions: readonly string[];
}

let navigateTo: NavigateFunction | undefined;
function Navigator(): ReactNode {
  navigateTo = useNavigate();
  return null;
}

export function page(
  listed: () => readonly Agent[],
  { strict = false }: { readonly strict?: boolean } = {}
) {
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  jest.useFakeTimers();
  jest.setSystemTime(NOW);
  const reads: StatesRead[] = [];
  let failure: Error | undefined;
  const answer = statesOf(listed);
  const states = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
    reads.push({ at: Date.now() - NOW, roles: [...roles], sessions: [...sessions] });
    if (failure !== undefined) throw failure;
    return answer(sessions, roles);
  });
  const fullReads: number[] = [];
  const full = spyOn(api, "listAgents").mockImplementation(async () => {
    fullReads.push(Date.now() - NOW);
    return [...listed()];
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = (children: ReactNode) => {
    const drawn = (
      <MemoryRouter initialEntries={["/issues/CORE-1"]}>
        <QueryClientProvider client={client}>
          <Navigator />
          <AgentRegistryPoller />
          {children}
        </QueryClientProvider>
      </MemoryRouter>
    );
    return strict ? <StrictMode>{drawn}</StrictMode> : drawn;
  };
  const view = render(tree(null));
  return {
    client,
    failWith(error: Error | undefined) {
      failure = error;
    },
    full,
    fullReads,
    async navigate(to: string) {
      await act(async () => {
        await navigateTo?.(to);
      });
    },
    reads,
    states,
    async show(children: ReactNode) {
      view.rerender(tree(children));
      await tick(0);
    },
    end() {
      view.unmount();
      realClock();
      environmentManager.setIsServer(() => wasServer);
      states.mockRestore();
      full.mockRestore();
      client.clear();
      navigateTo = undefined;
    },
  };
}
