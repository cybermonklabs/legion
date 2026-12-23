import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import type { Agent, AgentStateRow } from "../../api/types";
import { partyOfAddress, sessionOfAddress } from "./party-mention";

/** A session's running state, from the registry only. `running`: listed by the latest
 *  successful read naming it, with the listener calling it live. `unresponsive`: listed, but past
 *  the listener's live window and inside its gone horizon - it has missed heartbeats, it has not
 *  ended, and it keeps its roles and claims (dispatch://INFRA-392). `not-running`: the latest
 *  read naming it succeeded and does not list it. `unknown`: no successful read naming it yet, or
 *  the latest one failed. A row from a server that names no state is `running`, which is what
 *  membership alone ever meant. */
export type AgentState = "running" | "unresponsive" | "suspended" | "not-running" | "unknown";

export function listedAgentState(state: string): "running" | "unresponsive" | "suspended" {
  return state === "unresponsive" || state === "suspended" ? state : "running";
}

/**
 * A session as either read lists it, by the fields a states reader may draw: the states read's
 * row (`AgentStateRow`) and the full list's (`Agent`) both fit, and a field only the full list
 * carries (`open_asks`, `last_activity`, `tmux_place`) is not here, so the type check refuses a
 * states reader that draws one. `last_seen` is null for a live session from the states read.
 */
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

/** What a states reader draws: sessions by id, roles by token. A missing or empty one names
 *  nothing. */
export interface RegistryNames {
  readonly sessions?: readonly (string | null | undefined)[];
  readonly roles?: readonly (string | null | undefined)[];
}

/** The names delivery addresses draw: the session a `session:` address names and the role a
 *  `role:` address names (`partyOfAddress`); an address of no party draws none. */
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

/** The full list, which a reader of every session reads while it is open (`useAgentRows`). */
export const agentsQuery = () =>
  queryOptions({
    queryKey: ["agents"],
    queryFn: () => api.listAgents(),
    // Send preparation can await an already-mounted source: it must not pause offline.
    networkMode: "always",
    staleTime: 10_000,
  });

const SESSION = "session:";
const ROLE = "role:";

/** The sessions and the roles a chunk's values name, each value a party's address
 *  (`session:<id>`, `role:<token>`): `namesValues` read back. */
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

/** One chunk of the page's set, its values each a party's address, read as the states of the
 *  sessions and of the holders of the roles they name (`chunkNames`). */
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

/** The values `names` puts in the page's set, each once, sessions first. A name the route would
 *  refuse - empty, or longer than a reference's target may be, as `GET /api/v1/agents/known`
 *  refuses too - would fail every read of its chunk, so it is never sent and its state stays
 *  unknown. */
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

/** The lookup for one answer of either read, built once and shared by every reader of it. */
function registryLookup<Row extends Titled>(agents: readonly Row[]): RegistryLookup<Row> {
  let lookup = lookups.get(agents);
  if (lookup === undefined) {
    lookup = {
      byId: new Map(agents.map((agent) => [agent.session_id, agent])),
      titles: new Map(agents.map((agent) => [agent.session_id, agent.title])),
    };
    lookups.set(agents, lookup);
  }
  // The map was built from `agents` itself, so each value is one of its rows.
  return lookup as RegistryLookup<Row>;
}

/** The row the answer `agents` lists under `sessionId`, through the lookup every reader of that
 *  answer shares. */
export function registeredAgent<Row extends Titled>(
  agents: readonly Row[] | undefined,
  sessionId: string
): Row | undefined {
  return agents === undefined ? undefined : registryLookup(agents).byId.get(sessionId);
}

/** The title the answer `agents` gives `sessionId`, trimmed: undefined for a session it does not
 *  list or lists with a blank title, which names nobody. */
export function registeredTitle(
  agents: readonly Titled[] | undefined,
  sessionId: string
): string | undefined {
  return agents === undefined ? undefined : titleIn(registryLookup(agents).titles, sessionId);
}

/** The title `titles` gives `sessionId`, by `registeredTitle`'s rule. */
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
  /** The session's running state (`AgentState`). */
  state(sessionId: string): AgentState;
  /** The session's current registry title, when listed with a non-blank one. */
  title(sessionId: string): string | undefined;
  /** When the listener last heard the session (epoch ms), when listed with a time: the full list
   *  gives it for every session, the states read for an unresponsive one alone. */
  lastSeen(sessionId: string): number | undefined;
  /** Every listed session's registry title, for the contracts naming functions. */
  readonly titles: ReadonlyMap<string, string>;
  /** The rows the source lists for the reader's names - each named session, each named role's
   *  holder - kept through a failed read; while the full list is read, every row it lists.
   *  Undefined until a read naming any of them has answered. */
  readonly rows: readonly AgentRow[] | undefined;
  /** Every read the reader's names come from has answered and the latest succeeded: until then
   *  every state is `unknown`, so a view judging what the states decide judges nothing yet. A
   *  reader that names nothing has nothing to wait for. */
  readonly known: boolean;
  /** The latest read of one of the reader's names failed: its states are `unknown`, and a view
   *  that would judge an absence says it could not check instead. */
  readonly isError: boolean;
  /** Why it failed, while `isError`. */
  readonly failure: Error | undefined;
  /** The failed read's reason was Envoy answering that its agent list is refilling
   *  (`isAgentListRefilling`), which a view says in place of an unreachable listener. */
  readonly refilling: boolean;
}

export { chunkValues, ROLE, registryLookup, SESSION, sameValues };
