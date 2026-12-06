import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import {
  hashKey,
  type Query,
  type QueryClient,
  type QueryStatus,
  queryOptions,
  type RefetchOptions,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useSyncExternalStore } from "react";
import { useLocation } from "react-router-dom";

import { api, isAgentListRefilling } from "../../api/client";
import type { Agent, AgentStateRow } from "../../api/types";
import { partyOfAddress } from "./party-mention";
import { roleHolders } from "./role-holders";

/**
 * The agent registry as every surface reads it: the sessions the Envoy listener lists, as of
 * Dispatch's copy of its list, at most 5 s old, through two reads.
 *
 * The states read (`GET /api/v1/agents/states`) is the one every page sends: each states reader
 * names the sessions and the roles it draws (`useAgentRegistry`, `useAgentStates`, the names
 * `useAgentText` resolves), and the page's set keeps every one of them in the order it was first
 * named while the page stays at its route, and starts again at a route change (`RegistryPage`). The
 * set is asked in chunks of at most `KNOWN_SESSIONS_MAX` values, the first chunk filled first, so a
 * new name changes only the last chunk's request, and a list that mounts and unmounts rows as it
 * scrolls changes none. Its answer holds a live session's state with no `last_seen`, so a
 * heartbeat changes no answer.
 *
 * The full list (`GET /api/v1/agents`, `useAgentRows`) is read only by a reader of every session -
 * the Agents page, the machines' pages, the pickers and the compose dialogs - and only while it is
 * open. While one is, no chunk is read, and every states reader reads its state from the full list
 * once it has answered, so no page sends both reads.
 *
 * `AgentRegistryPoller`, mounted once in the app shell, refreshes each chunk every 15 s while a
 * states reader is mounted, and the full list instead while a full-list reader is. A reader never
 * polls on its own: TanStack runs one interval per observer, so N readers mounted at different
 * times would fetch up to N times per 15 s. The poller keeps TanStack's default of not polling a
 * hidden tab.
 */

/** A session's running state, from the registry only. `running`: listed by the latest
 *  successful read naming it, with the listener calling it live. `unresponsive`: listed, but past
 *  the listener's live window and inside its gone horizon - it has missed heartbeats, it has not
 *  ended, and it keeps its roles and claims (dispatch://INFRA-392). `not-running`: the latest
 *  read naming it succeeded and does not list it. `unknown`: no successful read naming it yet, or
 *  the latest one failed. A row from a server that names no state is `running`, which is what
 *  membership alone ever meant. */
export type AgentState = "running" | "unresponsive" | "not-running" | "unknown";

/** The poller's cadence while anything shows an agent. */
export const AGENT_REGISTRY_POLL_MS = 15_000;

declare global {
  interface Window {
    /** The browser suite's cadence for the poller, in milliseconds, set before the page loads
     *  (`e2e/agents.ts`, `pollAgentListEvery`): the rows that wait for the list to change on an open
     *  page then wait one short poll rather than a 15 s one. Unset in production. */
    __dispatchAgentRegistryPollMs?: number;
  }
}

/** The poller's cadence for both reads: `AGENT_REGISTRY_POLL_MS`, or the browser suite's own where
 *  it set a positive one (`window.__dispatchAgentRegistryPollMs`). Read at each render of the
 *  poller. */
export function agentRegistryPollMs(): number {
  const set = typeof window === "undefined" ? undefined : window.__dispatchAgentRegistryPollMs;
  return typeof set === "number" && Number.isFinite(set) && set > 0 ? set : AGENT_REGISTRY_POLL_MS;
}

/**
 * A session as either read lists it, by the fields a states reader may draw: the states read's
 * row (`AgentStateRow`) and the full list's (`Agent`) both fit, and a field only the full list
 * carries (`open_asks`, `last_activity`, `tmux_place`) is not here, so the type check refuses a
 * states reader that draws one. `last_seen` is null for a live session from the states read.
 */
export type AgentRow = Pick<
  AgentStateRow,
  "capabilities" | "dir" | "host" | "machine_id" | "roles" | "session_id" | "title"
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
    staleTime: 10_000,
  });

const SESSION = "session:";
const ROLE = "role:";

/** One chunk of the page's set, its values each a party's address (`session:<id>`,
 *  `role:<token>`), read as the states of those sessions and of the holders of those roles. */
export const agentStatesQuery = (values: readonly string[]) =>
  queryOptions({
    queryKey: ["agent-states", values],
    queryFn: () => {
      const sessions: string[] = [];
      const roles: string[] = [];
      for (const value of values) {
        if (value.startsWith(SESSION)) sessions.push(value.slice(SESSION.length));
        else roles.push(value.slice(ROLE.length));
      }
      return api.listAgentStates(sessions, roles);
    },
    staleTime: 10_000,
  });

/** The values a chunk's query names, or undefined for a query that is no chunk's. */
function chunkValues(queryKey: readonly unknown[]): readonly string[] | undefined {
  const [kind, values] = queryKey;
  return kind === "agent-states" && Array.isArray(values) ? (values as string[]) : undefined;
}

/** The values `names` puts in the page's set, each once, sessions first. A name the route would
 *  refuse - empty, or longer than a reference's target may be, as `GET /api/v1/agents/known`
 *  refuses too - would fail every read of its chunk, so it is never sent and its state stays
 *  unknown. */
function namesValues(names: RegistryNames): readonly string[] {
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
  const title = registeredAgent(agents, sessionId)?.title.trim();
  return title === undefined || title === "" ? undefined : title;
}

/** What the poller reads: the page's chunks, and whether a states reader and a full-list reader
 *  are mounted. */
interface PollState {
  readonly chunks: readonly (readonly string[])[];
  readonly full: boolean;
  readonly states: boolean;
}

function sameValues(left: readonly string[], right: readonly string[]): boolean {
  return left.length === right.length && left.every((value, index) => value === right[index]);
}

/** A store a `useSyncExternalStore` reader subscribes to, which tells each listener of a change
 *  (`notify`). */
class Subscribed {
  readonly #listeners = new Set<() => void>();

  readonly subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => {
      this.#listeners.delete(listener);
    };
  };

  protected notify(): void {
    for (const listener of this.#listeners) listener();
  }
}

/**
 * The page's set of names and its readers, one per query client. Every value a mounted reader
 * names is held while it is mounted; every value named since the route started is kept, in the
 * order it was first named, so a reader that unmounts takes nothing out of a chunk's request.
 * `restart` (a route change) keeps only what a mounted reader holds, in the same order.
 */
class RegistryPage extends Subscribed {
  readonly #held = new Map<string, number>();
  #kept: string[] = [];
  #at = new Map<string, number>();
  #chunks: readonly (readonly string[])[] = [];
  /** The chunks holding a reader's values, by what picks them out (`chunksOf`), so a reader
   *  reads the same array until one of its chunks changes. */
  #views = new Map<string, readonly (readonly string[])[]>();
  #statesReaders = 0;
  #fullReaders = 0;
  #poll: PollState = { chunks: [], full: false, states: false };

  /** Whether a full-list reader is mounted. */
  readonly fullWanted = (): boolean => this.#fullReaders > 0;

  readonly pollState = (): PollState => this.#poll;

  /** Holds `values` until the answer is called, adding each one the set does not keep yet. */
  name(values: readonly string[]): () => void {
    let grew = false;
    for (const value of values) {
      this.#held.set(value, (this.#held.get(value) ?? 0) + 1);
      if (!this.#at.has(value)) {
        this.#at.set(value, this.#kept.length);
        this.#kept.push(value);
        grew = true;
      }
    }
    if (grew) this.#rechunk();
    let released = false;
    return () => {
      if (released) return;
      released = true;
      for (const value of values) {
        const count = (this.#held.get(value) ?? 1) - 1;
        if (count > 0) this.#held.set(value, count);
        else this.#held.delete(value);
      }
    };
  }

  /** A route change: the set starts again from what the mounted readers hold. */
  restart(): void {
    const kept = this.#kept.filter((value) => this.#held.has(value));
    if (kept.length === this.#kept.length) return;
    this.#kept = kept;
    this.#at = new Map(kept.map((value, index) => [value, index]));
    this.#rechunk();
  }

  /** Counts a reader of `kind` until the answer is called. */
  count(kind: "full" | "states"): () => void {
    this.#adjust(kind, 1);
    let uncounted = false;
    return () => {
      if (uncounted) return;
      uncounted = true;
      this.#adjust(kind, -1);
    };
  }

  /** The chunks holding any of `values`, in the set's order: the same array while they stay. */
  chunksOf(values: readonly string[]): readonly (readonly string[])[] {
    const indices = new Set<number>();
    for (const value of values) {
      const at = this.#at.get(value);
      if (at !== undefined) indices.add(Math.floor(at / KNOWN_SESSIONS_MAX));
    }
    const ordered = [...indices].sort((left, right) => left - right);
    const view = ordered.map((index) => `${index}:${this.#chunks[index]?.length ?? 0}`).join(",");
    let chunks = this.#views.get(view);
    if (chunks === undefined) {
      chunks = ordered.map((index) => this.#chunks[index] ?? []);
      this.#views.set(view, chunks);
    }
    return chunks;
  }

  #adjust(kind: "full" | "states", by: number): void {
    if (kind === "full") this.#fullReaders += by;
    else this.#statesReaders += by;
    const full = this.#fullReaders > 0;
    const states = this.#statesReaders > 0;
    if (full !== this.#poll.full || states !== this.#poll.states) this.#publish();
  }

  #rechunk(): void {
    const chunks: (readonly string[])[] = [];
    for (let at = 0; at < this.#kept.length; at += KNOWN_SESSIONS_MAX) {
      const next = this.#kept.slice(at, at + KNOWN_SESSIONS_MAX);
      const previous = this.#chunks[chunks.length];
      chunks.push(previous !== undefined && sameValues(previous, next) ? previous : next);
    }
    this.#chunks = chunks;
    this.#views = new Map();
    this.#publish();
  }

  #publish(): void {
    this.#poll = {
      chunks: this.#chunks,
      full: this.#fullReaders > 0,
      states: this.#statesReaders > 0,
    };
    this.notify();
  }
}

/** What the states reads last settled for one value. */
interface StatesEntry {
  /** The rows of the latest read naming the value that succeeded, kept through a later failure,
   *  so a session's title goes on naming it. */
  readonly rows: readonly AgentStateRow[] | undefined;
  /** The latest read naming the value succeeded. */
  readonly current: boolean;
  /** Why the latest read naming the value failed, kept until a read naming it succeeds, whatever
   *  time passes: a view that mounts or draws again in that window names the same reason as the
   *  views around it. */
  readonly failure: Error | undefined;
}

/** What the states reads settled for each value, as one immutable snapshot per change. */
class StatesSnapshot {
  #titles: ReadonlyMap<string, string> | undefined;

  constructor(readonly entries: ReadonlyMap<string, StatesEntry>) {}

  entry(value: string): StatesEntry | undefined {
    return this.entries.get(value);
  }

  /** The session `sessionId`'s entry. */
  session(sessionId: string): StatesEntry | undefined {
    return this.entries.get(SESSION + sessionId);
  }

  /** Every session named by id with its title, as the read naming it last listed it. */
  titles(): ReadonlyMap<string, string> {
    if (this.#titles === undefined) {
      const titles = new Map<string, string>();
      for (const [value, entry] of this.entries) {
        if (!value.startsWith(SESSION)) continue;
        const sessionId = value.slice(SESSION.length);
        const row = registeredAgent(entry.rows, sessionId);
        if (row !== undefined) titles.set(sessionId, row.title);
      }
      this.#titles = titles;
    }
    return this.#titles;
  }
}

/**
 * The states reads' memory, one per query client: what each read of a chunk settled, for every
 * value it named, kept by value rather than by query, so a value whose chunk's request changes - a
 * new name in its chunk, a route change - keeps what the last read naming it said until the next
 * one answers. A read's failure is kept for each value it named until a read naming it succeeds.
 */
class StatesLedger extends Subscribed {
  #snapshot = new StatesSnapshot(new Map());

  readonly snapshot = (): StatesSnapshot => this.#snapshot;

  answered(values: readonly string[], rows: readonly AgentStateRow[]): void {
    this.#settle(values, (previous) =>
      previous?.rows === rows && previous.current && previous.failure === undefined
        ? previous
        : { current: true, failure: undefined, rows }
    );
  }

  failed(values: readonly string[], failure: Error): void {
    this.#settle(values, (previous) =>
      previous !== undefined && !previous.current && previous.failure === failure
        ? previous
        : { current: false, failure, rows: previous?.rows }
    );
  }

  #settle(
    values: readonly string[],
    next: (previous: StatesEntry | undefined) => StatesEntry
  ): void {
    let entries: Map<string, StatesEntry> | undefined;
    for (const value of values) {
      const previous = this.#snapshot.entry(value);
      const entry = next(previous);
      if (entry === previous) continue;
      entries ??= new Map(this.#snapshot.entries);
      entries.set(value, entry);
    }
    if (entries === undefined) return;
    this.#snapshot = new StatesSnapshot(entries);
    this.notify();
  }
}

/** Why each client's full list last failed, kept until a read of it succeeds, whatever time
 *  passes: the query clears its own error while a later read is out, and a view that mounts or
 *  draws again in that window must name the same reason as the views around it. Keyed by the
 *  query itself, so the reason goes with the query it explains - when its client drops it, or the
 *  client goes - and a second client, another page's or another case's, reads nothing of this
 *  one's. The states reads keep theirs by value (`StatesLedger`). */
const failures = new WeakMap<Query, Error>();

/** What picks the full list's query out of a client's cache. */
const AGENT_LIST_HASH = hashKey(agentsQuery().queryKey);

interface ClientRegistry {
  readonly ledger: StatesLedger;
  readonly page: RegistryPage;
}

const registries = new WeakMap<QueryClient, ClientRegistry>();

/** The settled answer `query` holds now, into the memory of its read. */
function settleQuery(registry: ClientRegistry, query: Query, settled: "error" | "success"): void {
  if (query.queryHash === AGENT_LIST_HASH) {
    if (settled === "error" && query.state.error !== null) failures.set(query, query.state.error);
    else if (settled === "success") failures.delete(query);
    return;
  }
  const values = chunkValues(query.queryKey);
  if (values === undefined) return;
  if (settled === "success" && Array.isArray(query.state.data)) {
    registry.ledger.answered(values, query.state.data as AgentStateRow[]);
  } else if (settled === "error" && query.state.error !== null) {
    registry.ledger.failed(values, query.state.error);
  }
}

/**
 * The registry of `client`: the page's set and the reads' memory. Made at the first read of it,
 * with one listener on the client's query cache, never removed: the cache holds it, so it lives
 * as long as the client. Each failure and each success of either read, as the query takes them,
 * goes into the memory of that read, so what it keeps is the latest answer whichever views were
 * mounted when it came; what the cache already holds when the listener is installed is kept as
 * well, so a page or a case without the poller, or one that put an answer in the cache itself,
 * reads it too.
 */
function registryOf(client: QueryClient): ClientRegistry {
  let registry = registries.get(client);
  if (registry !== undefined) return registry;
  const made: ClientRegistry = { ledger: new StatesLedger(), page: new RegistryPage() };
  registry = made;
  registries.set(client, made);
  const cache = client.getQueryCache();
  for (const query of cache.getAll()) {
    if (query.state.status === "success" || query.state.status === "error") {
      settleQuery(made, query, query.state.status);
    }
  }
  cache.subscribe((event) => {
    if (event.type !== "updated") return;
    const { action, query } = event;
    if (action.type === "error" || action.type === "success") settleQuery(made, query, action.type);
  });
  return made;
}

/** Why `client`'s full list last failed, while no read of it has succeeded since. */
function keptFailure(client: QueryClient): Error | undefined {
  registryOf(client);
  const query = client.getQueryCache().get(AGENT_LIST_HASH);
  return query === undefined ? undefined : failures.get(query);
}

interface Settled {
  readonly current: boolean;
  readonly failure: Error | undefined;
  readonly isError: boolean;
  readonly refilling: boolean;
}

/**
 * What the full list's reads last settled, for a reader of it whose query holds `error`,
 * `errorUpdateCount` and `status` now, rather than what a read of it is doing now: a read that is
 * out never takes the last answer away. A list that has only ever failed goes back to pending,
 * with no error, while each later read is out, and a view that read that as no answer yet would
 * drop what the failure said and say it again when the read lands on the same error.
 *
 * `current`: the latest read succeeded. `isError`: a failure has been recorded
 * (`errorUpdateCount`) and no read has succeeded since; the count stands through every later
 * read. `failure`: why that failure came - the query's `error`, else, while a later read is out
 * and the query holds none, the reason the reader's client keeps (`keptFailure`) until a read
 * succeeds - so every view of the list names the same reason throughout. `refilling`: that
 * reason is Envoy answering that its agent list is refilling (`isAgentListRefilling`), which a
 * view says in place of an unreachable listener. The states reads settle the same four by value
 * (`statesRegistry`).
 */
function listSettled(
  client: QueryClient,
  {
    error,
    errorUpdateCount,
    status,
  }: {
    readonly error: Error | null;
    readonly errorUpdateCount: number;
    readonly status: QueryStatus;
  }
): Settled {
  const current = status === "success";
  const isError = !current && errorUpdateCount > 0;
  const failure = error ?? keptFailure(client);
  return { current, failure, isError, refilling: isError && isAgentListRefilling(failure) };
}

/** `names`' values, the same array while they stay the same: a host builds its names anew on
 *  each render. */
function useNamedValues(names: RegistryNames): readonly string[] {
  const values = namesValues(names);
  const kept = useRef(values);
  if (!sameValues(kept.current, values)) kept.current = values;
  return kept.current;
}

/** Keeps `values` in the page's set while the caller is mounted, and counts the caller as a
 *  states reader while it is `counted` and names anything, so the shell's poller refreshes the
 *  chunks holding them. Registered after the commit, so every reader a commit mounts is in the
 *  set before the first chunk is read. */
function useRegistryPolling(page: RegistryPage, values: readonly string[], counted: boolean): void {
  useEffect(() => {
    if (values.length === 0) return;
    const release = page.name(values);
    const uncount = counted ? page.count("states") : undefined;
    return () => {
      uncount?.();
      release();
    };
  }, [counted, page, values]);
}

/** Reads the chunks holding `values` while `enabled`: a first load only, as a reader never
 *  refetches on mount or retries a failed read on mount - the shell's poller refreshes them, and
 *  a page draws an agent's name in many places, each of which would otherwise ask a failed chunk
 *  again. What they answer is read from the client's `StatesLedger`, not from these observers, so
 *  they draw nothing themselves. */
function useStatesReads(page: RegistryPage, values: readonly string[], enabled: boolean): void {
  const chunksOf = () => page.chunksOf(values);
  const chunks = useSyncExternalStore(page.subscribe, chunksOf, chunksOf);
  useQueries({
    queries: chunks.map((chunk) => ({
      ...agentStatesQuery(chunk),
      enabled,
      notifyOnChangeProps: [],
      refetchOnMount: false,
      retryOnMount: false,
    })),
  });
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

/** A listed row's own `state` decides: the listener judged it from the session's last
 *  registration, which is the one thing a list's membership cannot say, since both reads carry
 *  the unresponsive sessions beside the live ones. */
function rowState(row: AgentRow | undefined): AgentState {
  if (row === undefined) return "not-running";
  return row.state === "unresponsive" ? "unresponsive" : "running";
}

/** The registry as the full list `agents` says it, while a reader of every session is open. */
function listRegistry(agents: readonly Agent[] | undefined, settled: Settled): AgentRegistry {
  const lookup = registryLookup(agents ?? EMPTY_AGENTS);
  return {
    failure: settled.isError ? settled.failure : undefined,
    isError: settled.isError,
    known: settled.current,
    lastSeen: (sessionId) => lookup.byId.get(sessionId)?.last_seen,
    refilling: settled.refilling,
    rows: agents,
    state: (sessionId) => (settled.current ? rowState(lookup.byId.get(sessionId)) : "unknown"),
    title: (sessionId) => registeredTitle(agents, sessionId),
    titles: lookup.titles,
  };
}

/** The registry as the states reads say it, for a reader naming `values`. A live session's row
 *  holds no `last_seen`, so `lastSeen` gives none for it. */
function statesRegistry(states: StatesSnapshot, values: readonly string[]): AgentRegistry {
  let known = true;
  let failure: Error | undefined;
  let answered = false;
  const rows: AgentRow[] = [];
  const listed = new Set<string>();
  for (const value of values) {
    const entry = states.entry(value);
    if (entry?.current !== true) known = false;
    failure ??= entry?.failure;
    if (entry?.rows === undefined) continue;
    answered = true;
    const row = value.startsWith(SESSION)
      ? registeredAgent(entry.rows, value.slice(SESSION.length))
      : roleHolders(entry.rows).get(value.slice(ROLE.length));
    if (row !== undefined && !listed.has(row.session_id)) {
      listed.add(row.session_id);
      rows.push(row);
    }
  }
  const isError = failure !== undefined;
  return {
    failure,
    isError,
    known,
    lastSeen: (sessionId) =>
      registeredAgent(states.session(sessionId)?.rows, sessionId)?.last_seen ?? undefined,
    refilling: isError && isAgentListRefilling(failure),
    rows: answered ? rows : undefined,
    state: (sessionId) => {
      const entry = states.session(sessionId);
      return entry?.current === true ? rowState(registeredAgent(entry.rows, sessionId)) : "unknown";
    },
    title: (sessionId) => registeredTitle(states.session(sessionId)?.rows, sessionId),
    titles: states.titles(),
  };
}

/**
 * Reads the registry for the sessions and roles `names` draws. It keeps them in the page's set
 * while mounted, and, `enabled`, reads the chunks holding them (a first load only: the shell's
 * poller refreshes them) and counts with the poller as a states reader; disabled, it reads only
 * what the client already holds, so its states stay `unknown` until a read naming them lands.
 * While a full-list reader is open, every state comes from the full list once it has answered.
 */
export function useAgentRegistry(names: RegistryNames, enabled = true): AgentRegistry {
  const client = useQueryClient();
  const { ledger, page } = registryOf(client);
  const values = useNamedValues(names);
  useRegistryPolling(page, values, enabled);
  const full = useSyncExternalStore(page.subscribe, page.fullWanted, page.fullWanted);
  useStatesReads(page, values, enabled && !full);
  const { data, error, errorUpdateCount, status } = useQuery({
    ...agentsQuery(),
    enabled: enabled && full,
    refetchOnMount: false,
    retryOnMount: false,
  });
  const states = useSyncExternalStore(ledger.subscribe, ledger.snapshot, ledger.snapshot);
  // What the reads last settled, rather than what a read is doing now (`listSettled`): a view
  // that read a list gone back to pending as "no answer yet" would drop what the last answer
  // settled - the counts a refused list does not decide, and the page's word that it could not
  // check which claims have lapsed - and draw them again when the poll lands on the same error.
  // A failed refetch keeps the last answer's rows, so the state goes back to unknown while the
  // kept titles go on naming agents.
  const settled = listSettled(client, { error, errorUpdateCount, status });
  // The full list stands for every state once it has settled; until its first read lands the
  // chunks the page already read go on saying them.
  const fromList = full && (data !== undefined || settled.isError);
  const { current, failure, isError, refilling } = settled;
  return useMemo(
    () =>
      fromList
        ? listRegistry(data, { current, failure, isError, refilling })
        : statesRegistry(states, values),
    [current, data, failure, fromList, isError, refilling, states, values]
  );
}

/** One of the registry's lists as a view takes it: the rows of the last successful read through a
 *  failed one, so a view need not unmount what it shows. Those rows are that read's word: a failed
 *  read brings no list, so it neither ends a fact read from them nor starts one. A claim that an
 *  agent is gone (ended, offline, not matching, missing a capability, holding a lapsed claim)
 *  starts only from a `current` list - its latest read succeeded. `refilling` is the failed read's
 *  reason when Envoy answered that its list is refilling (`isAgentListRefilling`), which a view
 *  says in place of an unreachable listener. `isPending` holds only until a first read settles,
 *  and a failure - `isError`, `error` and `refilling` - stands through every later read until one
 *  succeeds. */
export interface AgentList<Row> {
  readonly agents: readonly Row[];
  readonly current: boolean;
  readonly error: string | undefined;
  readonly isError: boolean;
  readonly isPending: boolean;
  readonly refilling: boolean;
}

function failureText(isError: boolean, failure: Error | undefined): string | undefined {
  if (!isError) return undefined;
  return failure instanceof Error ? failure.message : "network error";
}

/** The rows of the sessions and roles `names` draws, as a list (`useAgentRegistry` says how they
 *  are read). */
export function useAgentStates(names: RegistryNames, enabled = true): AgentList<AgentRow> {
  const registry = useAgentRegistry(names, enabled);
  return useMemo(
    () => ({
      agents: registry.rows ?? EMPTY_AGENTS,
      current: registry.known,
      error: failureText(registry.isError, registry.failure),
      isError: registry.isError,
      isPending: !registry.known && !registry.isError,
      refilling: registry.refilling,
    }),
    [registry]
  );
}

/**
 * The full list, for a reader of every session, and only while it is mounted and `enabled`: the
 * Agents page, a machine's page and the machines list, the pickers and the mention options while
 * they are open, the compose dialogs and the broadcast page. While one is, the shell's poller
 * refreshes the full list in place of every chunk, and every states reader reads from it. It never
 * refetches on mount: the poller does.
 */
export function useAgentRows(
  enabled = true
): AgentList<Agent> & { readonly refetch: (options?: RefetchOptions) => Promise<unknown> } {
  const client = useQueryClient();
  const { page } = registryOf(client);
  useEffect(() => (enabled ? page.count("full") : undefined), [enabled, page]);
  const { data, error, errorUpdateCount, refetch, status } = useQuery({
    ...agentsQuery(),
    enabled,
    refetchOnMount: false,
  });
  const agents = data ?? EMPTY_AGENTS;
  // What the reads last settled, rather than what a read is doing now (`listSettled`): a view
  // that read a list gone back to pending as no answer yet would put its loading state in place
  // of the failure it said, and say the failure again when the read lands on it.
  const { current, failure, isError, refilling } = listSettled(client, {
    error,
    errorUpdateCount,
    status,
  });
  return useMemo(
    () => ({
      agents,
      current,
      error: failureText(isError, failure),
      isError,
      isPending: !current && !isError,
      refetch,
      refilling,
    }),
    [agents, current, failure, isError, refetch, refilling]
  );
}

/** The sessions a text names, held in the page's set from the commit after the render that named
 *  them until the naming hook unmounts. */
class TextNames {
  readonly #pending = new Set<string>();
  readonly #held = new Set<string>();
  #releases: (() => void)[] = [];

  readonly name = (sessionId: string): void => {
    if (!this.#held.has(sessionId)) this.#pending.add(sessionId);
  };

  hold(page: RegistryPage): void {
    if (this.#pending.size === 0) return;
    const sessions = [...this.#pending];
    this.#pending.clear();
    for (const session of sessions) this.#held.add(session);
    this.#releases.push(page.name(namesValues({ sessions })));
  }

  /** Lets every name go, to be held again by a mount that follows (StrictMode's second one). */
  release(): void {
    for (const release of this.#releases) release();
    this.#releases = [];
    for (const session of this.#held) this.#pending.add(session);
    this.#held.clear();
  }
}

/**
 * The titles the page's source holds - the full list while it is read, else what the states reads
 * last listed for each session named by id - and `name`, which puts a session a text resolves
 * into the page's set: collected while rendering and registered after the commit, so a session a
 * page names only in text keeps its current title. It reads nothing itself and is no states reader
 * of the poller's: the chunk that holds the name is read with the page's other names, so a session
 * named only in text is read only while a states reader is mounted on the page (a name's
 * `AgentName`, a claim chip, a reference), which is what makes the poller read the chunks.
 */
export function useAgentTitles(): {
  readonly name: (sessionId: string) => void;
  readonly registry: Pick<AgentRegistry, "title" | "titles">;
} {
  const client = useQueryClient();
  const { ledger, page } = registryOf(client);
  const named = useRef<TextNames | null>(null);
  named.current ??= new TextNames();
  const names = named.current;
  useEffect(() => {
    names.hold(page);
  });
  useEffect(() => () => names.release(), [names, page]);
  const full = useSyncExternalStore(page.subscribe, page.fullWanted, page.fullWanted);
  const listed = useQuery({ ...agentsQuery(), enabled: false }).data;
  const states = useSyncExternalStore(ledger.subscribe, ledger.snapshot, ledger.snapshot);
  const registry = useMemo(
    () =>
      full && listed !== undefined
        ? {
            title: (sessionId: string) => registeredTitle(listed, sessionId),
            titles: registryLookup(listed).titles,
          }
        : {
            title: (sessionId: string) =>
              registeredTitle(states.session(sessionId)?.rows, sessionId),
            titles: states.titles(),
          },
    [full, listed, states]
  );
  return useMemo(() => ({ name: names.name, registry }), [names, registry]);
}

/**
 * The one owner of the registry's refresh cadence, mounted once in the app shell, inside the
 * router: it restarts the page's set at each route change, and polls each chunk while a states
 * reader is mounted, or the full list alone while a full-list reader is.
 */
export function AgentRegistryPoller(): null {
  const client = useQueryClient();
  const { page } = registryOf(client);
  const { pathname } = useLocation();
  useEffect(() => {
    if (pathname !== "") page.restart();
  }, [page, pathname]);
  const { chunks, full, states } = useSyncExternalStore(
    page.subscribe,
    page.pollState,
    page.pollState
  );
  const pollMs = agentRegistryPollMs();
  const chunksPolled = states && !full;
  useQuery({
    ...agentsQuery(),
    enabled: full,
    refetchInterval: full ? pollMs : false,
    // Coming back on after a pause refetches only data at least one poll old, so a reader that
    // remounts moments after the last one unmounted does not add a request inside the cadence.
    staleTime: pollMs,
  });
  useQueries({
    queries: chunks.map((chunk) => ({
      ...agentStatesQuery(chunk),
      enabled: chunksPolled,
      refetchInterval: chunksPolled ? pollMs : false,
      staleTime: pollMs,
    })),
  });
  return null;
}
