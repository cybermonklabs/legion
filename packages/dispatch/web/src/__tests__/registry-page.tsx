import { jest, spyOn } from "bun:test";
import { environmentManager, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { DispatchQueryClient } from "../api/query-client";
import type { Agent } from "../api/types";
import { AgentRegistryPoller } from "../features/refs/agent-registry";
import { realClock, tick } from "./fake-clock";
import { statesOf } from "./registry-states";
import { api } from "./shared-api";

/** The moment a registry page (`page`) opens: where it sets the fake clock. */
export const NOW = Date.parse("2026-12-06T12:00:00Z");

/** A live session the listener lists, last heard 3 minutes before `NOW`, with `overrides`. */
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

/** A states read the page sent: when, in milliseconds after `NOW`, and what it named. */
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

/**
 * A page at `/issues/CORE-1` under the shell's poller (`AgentRegistryPoller`), in browser mode
 * on a fake clock set at `NOW`, with both registry reads spied and answered over the listener
 * `listed()` gives at each read: `reads` holds each states read and `fullReads` each read of the
 * full list, by when it was sent. `show` draws `children` in the page and lets the reads it
 * starts land, `navigate` moves the page's route, and `end` puts back everything the page set.
 * The preload imports TanStack before happy-dom, so TanStack defaults to server mode and
 * schedules no poll: the page needs browser mode and a fake clock to run the poller's interval.
 */
export function page(listed: () => readonly Agent[]) {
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
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = (children: ReactNode) => (
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={client}>
        <Navigator />
        <AgentRegistryPoller />
        {children}
      </QueryClientProvider>
    </MemoryRouter>
  );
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
