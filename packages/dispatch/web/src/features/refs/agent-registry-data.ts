import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import type { Agent, AgentStateRow } from "../../api/types";
import { partyOfAddress, sessionOfAddress } from "./party-mention";

export type AgentState = "running" | "unresponsive" | "suspended" | "not-running" | "unknown";

/** The state of a session the agent list names: a listed row is never not running or unknown. */
export type ListedAgentState = Extract<AgentState, "running" | "unresponsive" | "suspended">;

export function listedAgentState(state: string): ListedAgentState {
  return state === "unresponsive" || state === "suspended" ? state : "running";
}

export type AgentRow = Pick<
  AgentStateRow,
  | "capabilities"
  | "dir"
  | "host"
  | "machine_id"
  | "machine_label"
  | "roles"
  | "session_id"
  | "title"
> & {
  readonly last_seen: number | null;
  readonly state: string;
};

export interface RegistryNames {
  readonly sessions?: readonly (string | null | undefined)[];
  readonly roles?: readonly (string | null | undefined)[];
}

export function addressNames(addresses: Iterable<string | null | undefined>): RegistryNames {
  const sessions: string[] = [];
  const roles: string[] = [];
  for (const address of addresses) {
    const party = address == null ? undefined : partyOfAddress(address);
    if (party?.kind === "agent-session") sessions.push(party.session);
    else if (party?.kind === "role") roles.push(party.role);
  }
  return { roles, sessions };
}

export const agentsQuery = () =>
  queryOptions({
    queryKey: ["agents"],
    queryFn: () => api.listAgents(),
    networkMode: "always",
    staleTime: 10_000,
  });

const SESSION = "session:";
const ROLE = "role:";

export function chunkNames(values: readonly string[]): {
  readonly roles: string[];
  readonly sessions: string[];
} {
  const sessions: string[] = [];
  const roles: string[] = [];
  for (const value of values) {
    const session = sessionOfAddress(value);
    if (session !== undefined) sessions.push(session);
    else roles.push(value.slice(ROLE.length));
  }
  return { roles, sessions };
}

export const agentStatesQuery = (values: readonly string[]) =>
  queryOptions({
    queryKey: ["agent-states", values],
    queryFn: () => {
      const { roles, sessions } = chunkNames(values);
      return api.listAgentStates(sessions, roles);
    },
    networkMode: "always",
    staleTime: 10_000,
  });

function chunkValues(queryKey: readonly unknown[]): readonly string[] | undefined {
  const [kind, values] = queryKey;
  return kind === "agent-states" && Array.isArray(values) ? (values as string[]) : undefined;
}

export function namesValues(names: RegistryNames): readonly string[] {
  const values = new Set<string>();
  const add = (prefix: string, name: string | null | undefined) => {
    if (name && referenceTargetFits(name)) values.add(prefix + name);
  };
  for (const session of names.sessions ?? []) add(SESSION, session);
  for (const role of names.roles ?? []) add(ROLE, role);
  return [...values];
}

type Titled = Pick<AgentRow, "session_id" | "title">;

interface RegistryLookup<Row> {
  readonly byId: ReadonlyMap<string, Row>;
  readonly titles: ReadonlyMap<string, string>;
}

export const EMPTY_AGENTS: readonly Agent[] = [];
const lookups = new WeakMap<readonly Titled[], RegistryLookup<Titled>>();

function registryLookup<Row extends Titled>(agents: readonly Row[]): RegistryLookup<Row> {
  let lookup = lookups.get(agents);
  if (lookup === undefined) {
    lookup = {
      byId: new Map(agents.map((agent) => [agent.session_id, agent])),
      titles: new Map(agents.map((agent) => [agent.session_id, agent.title])),
    };
    lookups.set(agents, lookup);
  }
  return lookup as RegistryLookup<Row>;
}

export function registeredAgent<Row extends Titled>(
  agents: readonly Row[] | undefined,
  sessionId: string
): Row | undefined {
  return agents === undefined ? undefined : registryLookup(agents).byId.get(sessionId);
}

export function registeredTitle(
  agents: readonly Titled[] | undefined,
  sessionId: string
): string | undefined {
  return agents === undefined ? undefined : titleIn(registryLookup(agents).titles, sessionId);
}

export function titleIn(
  titles: ReadonlyMap<string, string>,
  sessionId: string
): string | undefined {
  const title = titles.get(sessionId)?.trim();
  return title === undefined || title === "" ? undefined : title;
}

function sameValues(left: readonly string[], right: readonly string[]): boolean {
  return left.length === right.length && left.every((value, index) => value === right[index]);
}

export interface AgentRegistry {
  state(sessionId: string): AgentState;
  title(sessionId: string): string | undefined;
  lastSeen(sessionId: string): number | undefined;
  readonly titles: ReadonlyMap<string, string>;
  readonly rows: readonly AgentRow[] | undefined;
  readonly known: boolean;
  readonly isError: boolean;
  readonly failure: Error | undefined;
  readonly refilling: boolean;
}

export { chunkValues, ROLE, registryLookup, SESSION, sameValues };
