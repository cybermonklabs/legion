import type { AgentsLiveView } from "@legion/contracts";
import { QueryClientProvider, environmentManager } from "@tanstack/react-query";
import { jest, spyOn } from "bun:test";
import { act, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { liveSocketFor } from "../api/live-socket";
import { DispatchQueryClient } from "../api/query-client";
import type { Agent } from "../api/types";
import { AgentRegistryViews } from "../features/refs/agent-registry";
import { realClock, tick } from "./fake-clock";
import type { FakeLiveSocket } from "./live-socket-harness";
import { answerRegistry } from "./registry-states";
import { api } from "./shared-api";
import { isAgentListRefilling } from "../api/client";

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

/** A scoped view read at subscription or an explicit server update, relative to `NOW`. */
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

/** Keep the real registry and projection in naming-lifetime tests. `send` replaces a poll tick
 *  with a server update; route spies remain unanswered so an accidental HTTP read fails. `end`
 *  also ends the list views the page served, so a second page in the same row starts with none
 *  of the first's subscribes, holds or cuts. */
export function page(listed: () => readonly Agent[]) {
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  jest.useFakeTimers();
  jest.setSystemTime(NOW);
  const reads: StatesRead[] = [];
  const fullReads: number[] = [];
  const { listAgents: full, listAgentStates: states, views } = answerRegistry(() => [...listed()]);
  const active = new Map<FakeLiveSocket, Map<string, AgentsLiveView>>();
  const record = (view: AgentsLiveView) => {
    const at = Date.now() - NOW;
    if ("all" in view) {
      fullReads.push(at);
      return;
    }
    const query = new URLSearchParams(view.query);
    reads.push({ at, roles: query.getAll("role"), sessions: query.getAll("id") });
  };
  const stop = views.sockets.onSend((socket, frame) => {
    if (frame.type === "unsubscribe") {
      active.get(socket)?.delete(frame.sub);
      return;
    }
    if (frame.view.kind !== "agents") return;
    let held = active.get(socket);
    if (held === undefined) {
      held = new Map();
      active.set(socket, held);
    }
    held.set(frame.sub, frame.view);
    record(frame.view);
  });
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = (children: ReactNode) => (
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={client}>
        <Navigator />
        <AgentRegistryViews />
        {children}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(null));
  return {
    client,
    failWith(error: Error | undefined) {
      views.agents.listener(
        error === undefined ? "answered" : isAgentListRefilling(error) ? "refilling" : "unreachable"
      );
    },
    full,
    fullReads,
    async navigate(to: string) {
      await act(async () => {
        await navigateTo?.(to);
      });
      await tick(0);
    },
    reads,
    states,
    views,
    async send() {
      for (const [socket, held] of active) {
        if (socket.readyState !== 1) continue;
        for (const scope of held.values()) record(scope);
      }
      await views.agents.send();
      await tick(0);
    },
    async show(children: ReactNode) {
      view.rerender(tree(children));
      await tick(0);
    },
    end() {
      view.unmount();
      liveSocketFor(client).close();
      stop();
      views.restore();
      realClock();
      environmentManager.setIsServer(() => wasServer);
      states.mockRestore();
      full.mockRestore();
      client.clear();
      navigateTo = undefined;
    },
  };
}
