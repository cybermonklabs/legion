import type { Agent } from "../../api/types";

export function runningAgent(overrides: Partial<Agent> = {}): Agent {
  return {
    capabilities: [],
    dir: "/home/alice/legion",
    held_reason: null,
    host: "devbox-alice",
    last_activity: null,
    last_seen: 1,
    machine_id: "devbox-alice",
    open_asks: 0,
    roles: [],
    session_id: "sess-1",
    state: "live",
    title: "Reviewing LEGION-587",
    ...overrides,
  };
}
