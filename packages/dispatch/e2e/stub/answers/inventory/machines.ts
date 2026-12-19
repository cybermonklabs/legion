/** Inventory entries for `e2e/machines.stub.e2e.ts`: the sessions `GET /api/v1/agents` lists in
 *  the two machines states (`states/machines.ts`), which every machine page and the Agents page
 *  draw from, and the counts of each session's asks beside them. The shell's other reads are the
 *  smoke family's. */
import { agents } from "../builders/agents";
import { sessionAskCounts } from "../builders/asks";
import { defineGetEntry } from "../get-entry";
import {
  MACHINES_ONE_SESSIONS,
  MACHINES_SESSIONS,
  type MachineSession,
  machinesOneState,
  machinesState,
} from "../states/machines";
import type { AnswerComparison, InventoryEntry } from "../types";

/** The fixed base time for `agentList`'s `last_seen` values. Subtracting each session's age keeps
 *  the heartbeat order. The value test compares session fields but not the server-minted
 *  `last_seen`. */
const SEEN_AT = 1796407748497;

/** The list as Dispatch answers it: newest heartbeat first, then by session id
 *  (`packages/envoy/internal/dispatch/api/agents.go:167-172`), each session with no open ask and
 *  no activity of its own in Dispatch. */
function agentList(sessions: readonly MachineSession[]) {
  return [...sessions]
    .sort((left, right) => left.age - right.age || (left.id < right.id ? -1 : 1))
    .map((session) => ({
      session_id: session.id,
      title: session.title,
      dir: session.dir ?? "/workspaces/legion",
      machine_id: session.host,
      host: session.host,
      ...(session.place === undefined ? {} : { tmux_place: session.place }),
      roles: [],
      capabilities: ["aside", "btw"],
      last_seen: SEEN_AT - session.age,
      state: "live" as const,
      open_asks: 0,
      last_activity: null,
    }));
}

/** What the pages read of each session: its id and title in its pane, the machine it is on, the
 *  directory that marks a shared name, its tmux place, and the state the Agents page groups it
 *  by. */
function sessionComparisons(
  sessions: readonly MachineSession[]
): readonly [AnswerComparison, ...AnswerComparison[]] {
  return [
    { kind: "length", pointer: "" },
    ...agentList(sessions).flatMap((session, at) => [
      { kind: "value" as const, pointer: `/${at}/session_id` },
      { kind: "value" as const, pointer: `/${at}/title` },
      { kind: "value" as const, pointer: `/${at}/host` },
      { kind: "value" as const, pointer: `/${at}/dir` },
      { kind: "value" as const, pointer: `/${at}/state` },
      ...("tmux_place" in session
        ? [{ kind: "value" as const, pointer: `/${at}/tmux_place` }]
        : []),
    ]),
  ];
}

export const machinesAgents = defineGetEntry(machinesState, {
  id: "machines-agents",
  answer: () => agents(agentList(MACHINES_SESSIONS)),
  compare: sessionComparisons(MACHINES_SESSIONS),
  minted: MACHINES_SESSIONS.map((_, at) => `/${at}/last_seen`),
  path: "/api/v1/agents",
});

export const machinesOneAgents = defineGetEntry(machinesOneState, {
  id: "machines-one-agents",
  answer: () => agents(agentList(MACHINES_ONE_SESSIONS)),
  compare: sessionComparisons(MACHINES_ONE_SESSIONS),
  minted: MACHINES_ONE_SESSIONS.map((_, at) => `/${at}/last_seen`),
  path: "/api/v1/agents",
});

/** No session of either state wrote an ask, so the pages count none for any session. */
export const machinesSessionAskCounts = defineGetEntry(machinesState, {
  id: "machines-session-ask-counts",
  answer: () => sessionAskCounts(),
  compare: [{ kind: "length", pointer: "/sessions" }],
  path: "/api/v1/me/asks/by-session",
});

export const machinesInventory: readonly InventoryEntry[] = [
  machinesAgents,
  machinesOneAgents,
  machinesSessionAskCounts,
];
