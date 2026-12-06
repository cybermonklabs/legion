import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import {
  hashKey,
  type Query,
  type QueryCache,
  type QueryClient,
  type QueryStatus,
  queryOptions,
  type RefetchOptions,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { createContext, useContext, useEffect, useMemo, useRef, useSyncExternalStore } from "react";
import { useLocation } from "react-router-dom";

import { api, isAgentListRefilling } from "../../api/client";
import type { Agent, AgentStateRow } from "../../api/types";
import { partyOfAddress, sessionOfAddress } from "./party-mention";
import { roleHolders } from "./role-holders";

/**
 * The agent registry as every surface reads it: the sessions the Envoy listener lists, as of
 * Dispatch's copy of its list, at most 5 s old, through two reads.
 *
 * The states read (`GET /api/v1/agents/states`) is the one every page sends: each states reader
 * names the sessions and the roles it draws (`useAgentRegistry`, `useAgentStates`, the names
 * `useAgentText` resolves), and the page's set keeps every one of them in the order it was first
 * named while the page stays at its route, and starts again at a route change (`RegistryPage`).
 * A draft's names are held only while the draft names them (`DraftNaming`, `keep: false`), so a
 * party typed a letter at a time leaves nothing of its prefixes in the set. The set is asked in
 * chunks of at most `KNOWN_SESSIONS_MAX` values, the first chunk filled first, so a new name
 * changes only the last chunk's request, and a list that mounts and unmounts rows as it scrolls
 * changes none. Its answer holds a live session's state with no `last_seen`, so a heartbeat
 * changes no answer.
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

/** The values a chunk's query names, or undefined for a query that is no chunk's. */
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

/** How many readers of one kind a page holds, as a store of whether it holds any: it tells its
 *  listeners only when the first one comes or the last one goes, so a reader that reads nothing
 *  else of the page is not told of each name its set gains. */
class ReaderCount extends Subscribed {
  #count = 0;

  /** Whether a reader of the kind is mounted. */
  readonly any = (): boolean => this.#count > 0;

  adjust(by: number): void {
    const was = this.any();
    this.#count += by;
    if (this.any() !== was) this.notify();
  }
}

/** Takes one off `value`'s count, and the value out of `counts` at none. */
function countDown(counts: Map<string, number>, value: string): void {
  const count = (counts.get(value) ?? 1) - 1;
  if (count > 0) counts.set(value, count);
  else counts.delete(value);
}

/**
 * The page's set of names and its readers, one per query client. Every value a mounted reader
 * names is held while it is mounted. A value named to be kept stays once its last reader lets it
 * go, until the route changes, so a reader that unmounts takes nothing out of a chunk's request; a
 * value only drafts name (`keep: false`) leaves the set with its last naming, so a party typed a
 * letter at a time leaves no prefix behind. The set holds its values in the order they were first
 * named. `restart` (a route change) keeps only what a mounted reader holds, in the same order.
 *
 * A change to the set is cut into chunks at the next read of them (`chunksOf`, `pollState`), and
 * the listeners are told of it once, in a microtask, however many names one commit's readers add.
 */
class RegistryPage extends Subscribed {
  /** How many mounted namings hold each value, and how many of those keep it. */
  readonly #held = new Map<string, number>();
  readonly #keeping = new Map<string, number>();
  /** The values named to be kept since the route started, which stay past their last release. */
  #kept = new Set<string>();
  /** The set, in the order its values were first named, and each value's place in it. */
  #values: string[] = [];
  #at = new Map<string, number>();
  #chunks: readonly (readonly string[])[] = [];
  /** The set changed since `#chunks` was cut from it. */
  #stale = false;
  /** The listeners are to be told of a change to the set, in a microtask queued for it. */
  #telling = false;
  /** The chunks holding a reader's values, by the places of those chunks, so a reader reads the
   *  same array until the set's chunks change (`#cut` starts the views again). */
  #views = new Map<string, readonly (readonly string[])[]>();
  /** The full-list readers, a store of their own: a reader that asks only whether one is mounted
   *  subscribes to it alone. */
  readonly full = new ReaderCount();
  #statesReaders = 0;
  #poll: PollState = { chunks: [], full: false, states: false };
  readonly #restarting = new Set<() => void>();

  onRestart(listener: () => void): () => void {
    this.#restarting.add(listener);
    return () => {
      this.#restarting.delete(listener);
    };
  }

  readonly pollState = (): PollState => {
    this.#cut();
    return this.#poll;
  };

  /** Holds `values` until the answer is called, adding each one the set does not hold yet;
   *  `keep`, each stays in the set after that until the route changes. */
  name(values: readonly string[], keep: boolean): () => void {
    let grew = false;
    for (const value of values) {
      this.#held.set(value, (this.#held.get(value) ?? 0) + 1);
      if (keep) {
        this.#keeping.set(value, (this.#keeping.get(value) ?? 0) + 1);
        this.#kept.add(value);
      }
      if (!this.#at.has(value)) {
        this.#at.set(value, this.#values.length);
        this.#values.push(value);
        grew = true;
      }
    }
    if (grew) this.#changed();
    let released = false;
    return () => {
      if (released) return;
      released = true;
      for (const value of values) {
        countDown(this.#held, value);
        if (keep) countDown(this.#keeping, value);
      }
      this.#hold((value) => this.#held.has(value) || this.#kept.has(value));
    };
  }

  /** A route change: the set starts again from what the mounted readers hold, and keeps past
   *  their release only what a mounted reader names to be kept. */
  restart(): void {
    for (const restart of this.#restarting) restart();
    this.#kept = new Set(this.#keeping.keys());
    this.#hold((value) => this.#held.has(value));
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

  /** Whether the set holds `value` now. */
  holds(value: string): boolean {
    return this.#at.has(value);
  }

  /** The chunks holding any of `values`, in the set's order: the same array while they stay. */
  chunksOf(values: readonly string[]): readonly (readonly string[])[] {
    this.#cut();
    const indices = new Set<number>();
    for (const value of values) {
      const at = this.#at.get(value);
      if (at !== undefined) indices.add(Math.floor(at / KNOWN_SESSIONS_MAX));
    }
    const ordered = [...indices].sort((left, right) => left - right);
    const view = ordered.join(",");
    let chunks = this.#views.get(view);
    if (chunks === undefined) {
      chunks = ordered.map((index) => this.#chunks[index] ?? []);
      this.#views.set(view, chunks);
    }
    return chunks;
  }

  /** Keeps in the set only the values `stays` holds, in their order. */
  #hold(stays: (value: string) => boolean): void {
    const values = this.#values.filter(stays);
    if (values.length === this.#values.length) return;
    this.#values = values;
    this.#at = new Map(values.map((value, index) => [value, index]));
    this.#changed();
  }

  #adjust(kind: "full" | "states", by: number): void {
    if (kind === "full") this.full.adjust(by);
    else this.#statesReaders += by;
    const full = this.full.any();
    const states = this.#statesReaders > 0;
    if (full === this.#poll.full && states === this.#poll.states) return;
    this.#poll = { chunks: this.#poll.chunks, full, states };
    this.notify();
  }

  #changed(): void {
    this.#stale = true;
    if (this.#telling) return;
    this.#telling = true;
    queueMicrotask(() => {
      this.#telling = false;
      this.notify();
    });
  }

  /** Cuts the set into its chunks again where it changed, keeping each chunk whose values stay. */
  #cut(): void {
    if (!this.#stale) return;
    this.#stale = false;
    const chunks: (readonly string[])[] = [];
    for (let at = 0; at < this.#values.length; at += KNOWN_SESSIONS_MAX) {
      const next = this.#values.slice(at, at + KNOWN_SESSIONS_MAX);
      const previous = this.#chunks[chunks.length];
      chunks.push(previous !== undefined && sameValues(previous, next) ? previous : next);
    }
    const kept = chunks.length === this.#chunks.length;
    if (kept && chunks.every((chunk, index) => chunk === this.#chunks[index])) return;
    this.#chunks = chunks;
    this.#views = new Map();
    this.#poll = { ...this.#poll, chunks };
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

/** The row `rows` lists for one value of the set: the session a `session:` value names, or the
 *  holder of the role a `role:` value names (`roleHolders`). */
function valueRow<Row extends AgentRow>(
  rows: readonly Row[] | undefined,
  value: string
): Row | undefined {
  if (rows === undefined) return undefined;
  const session = sessionOfAddress(value);
  return session === undefined
    ? roleHolders(rows).get(value.slice(ROLE.length))
    : registeredAgent(rows, session);
}

/** Whether two state rows say the same of their session, field by field: a list that is null
 *  draws as an empty one. */
function sameStateRow(left: AgentStateRow | undefined, right: AgentStateRow | undefined): boolean {
  if (left === undefined || right === undefined) return left === right;
  return (
    left.session_id === right.session_id &&
    left.title === right.title &&
    left.dir === right.dir &&
    left.machine_id === right.machine_id &&
    left.host === right.host &&
    left.state === right.state &&
    left.last_seen === right.last_seen &&
    sameValues(left.roles ?? [], right.roles ?? []) &&
    sameValues(left.capabilities ?? [], right.capabilities ?? [])
  );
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
        const sessionId = sessionOfAddress(value);
        if (sessionId === undefined) continue;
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
 * A value's entry goes once the cache holds no read naming it and the page's set no longer holds
 * it (`forget`).
 */
class StatesLedger extends Subscribed {
  #snapshot = new StatesSnapshot(new Map());

  readonly snapshot = (): StatesSnapshot => this.#snapshot;

  /** A read naming `values` answered `rows`. A value whose entry is current, with no failure,
   *  keeps that entry while the answer's row of it is the same field by field: every reader of
   *  an entry reads only the value's own row (`valueRow`), so it has nothing new to draw. */
  answered(values: readonly string[], rows: readonly AgentStateRow[]): void {
    this.#settle(values, (previous, value) =>
      previous?.current === true &&
      previous.failure === undefined &&
      (previous.rows === rows ||
        sameStateRow(valueRow(previous.rows, value), valueRow(rows, value)))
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

  /** Drops the entry of each of `values`. */
  forget(values: readonly string[]): void {
    let entries: Map<string, StatesEntry> | undefined;
    for (const value of values) {
      if (!this.#snapshot.entries.has(value)) continue;
      entries ??= new Map(this.#snapshot.entries);
      entries.delete(value);
    }
    if (entries === undefined) return;
    this.#snapshot = new StatesSnapshot(entries);
    this.notify();
  }

  #settle(
    values: readonly string[],
    next: (previous: StatesEntry | undefined, value: string) => StatesEntry
  ): void {
    let entries: Map<string, StatesEntry> | undefined;
    for (const value of values) {
      const previous = this.#snapshot.entry(value);
      const entry = next(previous, value);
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

/** Drops from `registry`'s memory each value the chunk query `removed` named that no chunk query
 *  `cache` still holds names and that the page's set no longer holds: once the cache has let every
 *  read naming a value go, so does its memory, but a value a mounted reader names keeps what the
 *  reads last said of it until the next one answers, whichever query the cache dropped. */
function forgetUnnamed(registry: ClientRegistry, cache: QueryCache, removed: Query): void {
  const values = chunkValues(removed.queryKey);
  if (values === undefined) return;
  const named = new Set<string>();
  for (const query of cache.getAll()) {
    for (const value of chunkValues(query.queryKey) ?? []) named.add(value);
  }
  registry.ledger.forget(
    values.filter((value) => !named.has(value) && !registry.page.holds(value))
  );
}

/**
 * The registry of `client`: the page's set and the reads' memory. Made at the first read of it,
 * with one listener on the client's query cache, never removed: the cache holds it, so it lives
 * as long as the client. Each failure and each success of either read, as the query takes them,
 * goes into the memory of that read, so what it keeps is the latest answer whichever views were
 * mounted when it came, until the cache removes the last read naming a value the page's set no
 * longer holds. What the cache already holds when the listener is installed is kept as well - a
 * query's answer, then its failure where it holds one, so the rows of a read before a failed one
 * stay - so a page or a case without the poller, or one that put an answer in the cache itself,
 * reads it too.
 */
function registryOf(client: QueryClient): ClientRegistry {
  const registry = registries.get(client);
  if (registry !== undefined) return registry;
  const made: ClientRegistry = { ledger: new StatesLedger(), page: new RegistryPage() };
  registries.set(client, made);
  const cache = client.getQueryCache();
  for (const query of cache.getAll()) {
    if (Array.isArray(query.state.data)) settleQuery(made, query, "success");
    if (query.state.status === "error") settleQuery(made, query, "error");
  }
  cache.subscribe((event) => {
    if (event.type === "removed") forgetUnnamed(made, cache, event.query);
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

/** Holds `values` in the page's set while the caller is mounted - past that, until the route
 *  changes, where it `keep`s them - and counts the caller as a states reader while it is
 *  `counted` and names anything, so the shell's poller refreshes the chunks holding them.
 *  Registered after the commit, so every reader a commit mounts is in the set before the first
 *  chunk is read. */
function useRegistryPolling(
  page: RegistryPage,
  values: readonly string[],
  counted: boolean,
  keep: boolean
): void {
  useEffect(() => {
    if (values.length === 0) return;
    const release = page.name(values, keep);
    const uncount = counted ? page.count("states") : undefined;
    return () => {
      uncount?.();
      release();
    };
  }, [counted, keep, page, values]);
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
    const row = valueRow(entry.rows, value);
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

/** The rows a press needs before it can judge these parties' capabilities. Reuse the registry's
 *  answered source, or await its read: no answer is not an empty list. Names added by the press
 *  are transient, so a send before a draft's debounce neither keeps prefixes nor starts another
 *  poller. While a full-list reader is open, await that list instead of reading states beside it. */
export async function readAgentStates(
  client: QueryClient,
  names: RegistryNames
): Promise<readonly AgentRow[]> {
  const { ledger, page } = registryOf(client);
  if (page.full.any()) {
    const query = client.getQueryState<readonly Agent[]>(agentsQuery().queryKey);
    if (query?.status === "success") return query.data ?? EMPTY_AGENTS;
    return client.fetchQuery({ ...agentsQuery(), staleTime: 0 });
  }
  const values = namesValues(names);
  const registry = statesRegistry(ledger.snapshot(), values);
  if (registry.known) return registry.rows ?? EMPTY_AGENTS;
  const release = page.name(values, false);
  try {
    const answers = await Promise.all(
      page
        .chunksOf(values)
        .map((chunk) => client.fetchQuery({ ...agentStatesQuery(chunk), staleTime: 0 }))
    );
    const rows = new Map<string, AgentRow>();
    for (const answer of answers) {
      for (const row of answer) rows.set(row.session_id, row);
    }
    return [...rows.values()];
  } finally {
    release();
  }
}

/** A draft's naming generation, stable until its references change. Changing it recollects text
 *  names, including memoized text, so removed references release their holds. Outside a draft,
 *  names are kept until the route changes. */
export const DraftNaming = createContext<string | undefined>(undefined);

/** Text names inside are passive, as `agentNames="cache"` asks (`CachedAuthor`) and Dashboard
 *  names its records: read the page's source and hold names in its set, but start no states read
 *  or poll. A state-mark reader inside still reads its states as usual. */
export const CachedNaming = createContext(false);

/** How a registry reader holds its names in the page's set: `keep: false` only while it names
 *  them, as a draft's parties are held; unset, as `DraftNaming` says, which keeps them past the
 *  reader until the route changes everywhere but inside a draft. */
export interface Naming {
  readonly keep?: boolean;
}

/**
 * Reads the registry for the sessions and roles `names` draws. It holds them in the page's set
 * while mounted (`naming` says how long past that), and, `enabled`, reads the chunks holding them
 * (a first load only: the shell's poller refreshes them) and counts with the poller as a states
 * reader; disabled, it reads only what the client already holds, so its states stay `unknown`
 * until a read naming them lands. While a full-list reader is open, every state comes from the
 * full list once it has answered.
 */
export function useAgentRegistry(
  names: RegistryNames,
  enabled = true,
  naming: Naming = {}
): AgentRegistry {
  const client = useQueryClient();
  const { ledger, page } = registryOf(client);
  const values = useNamedValues(names);
  const draft = useContext(DraftNaming);
  useRegistryPolling(page, values, enabled, naming.keep ?? draft === undefined);
  const full = useSyncExternalStore(page.full.subscribe, page.full.any, page.full.any);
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
 *  are read and how `naming` holds them). */
export function useAgentStates(
  names: RegistryNames,
  enabled = true,
  naming: Naming = {}
): AgentList<AgentRow> {
  const registry = useAgentRegistry(names, enabled, naming);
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

/** The sessions a text generation names, held after commit. Route changes and draft edits start
 *  a fresh generation so memoized text recollects its names once, not on unrelated renders.
 *  Outside `CachedNaming`, held names count as a states reader of the shared poller. */
class TextNames extends Subscribed {
  readonly #pending = new Set<string>();
  readonly #held = new Set<string>();
  #releases: (() => void)[] = [];
  #uncount: (() => void) | undefined;
  #name = this.#makeName();

  readonly snapshot = (): ((sessionId: string) => void) => this.#name;

  #makeName(): (sessionId: string) => void {
    return (sessionId) => {
      if (!this.#held.has(sessionId)) this.#pending.add(sessionId);
    };
  }

  readonly restart = (): void => {
    this.release();
    this.#pending.clear();
    this.#name = this.#makeName();
    this.notify();
  };

  /** Holds each name named since the last call, kept past its release where `keep`, and counts
   *  the naming hook as a states reader while `counted` and holding any values. */
  hold(page: RegistryPage, keep: boolean, counted: boolean): void {
    if (this.#pending.size > 0) {
      const sessions = [...this.#pending];
      this.#pending.clear();
      for (const session of sessions) this.#held.add(session);
      const values = namesValues({ sessions });
      if (values.length > 0) this.#releases.push(page.name(values, keep));
    }
    if (counted && this.#releases.length > 0) this.#uncount ??= page.count("states");
    else {
      this.#uncount?.();
      this.#uncount = undefined;
    }
  }

  /** Lets every name and the count go, to be held and counted again by a mount that follows
   *  (StrictMode's second one). */
  release(): void {
    this.#uncount?.();
    this.#uncount = undefined;
    for (const release of this.#releases) release();
    this.#releases = [];
    for (const session of this.#held) this.#pending.add(session);
    this.#held.clear();
  }
}

/**
 * The titles the page's source holds - the full list while it is read, else what the states reads
 * last listed for each session named by id - and `name`, which puts a session a text resolves
 * into the page's set (held there as `DraftNaming` says): collected while rendering and
 * registered after the commit, so a session a page names only in text keeps its current title. It
 * reads nothing itself; outside `CachedNaming`, while it holds a name it is a states reader of the
 * poller's (`TextNames`), so the shell's poller reads the chunk holding that name and refreshes it
 * at the page's one cadence even where nothing else on the page draws a state, and reads no chunk
 * while a full-list reader is open. `CachedNaming` keeps explicit cache-only consumers passive.
 */
export function useAgentTitles(...sources: readonly [unknown, ...unknown[]]): {
  readonly name: (sessionId: string) => void;
  readonly registry: Pick<AgentRegistry, "title" | "titles">;
} {
  const client = useQueryClient();
  const { ledger, page } = registryOf(client);
  const draft = useContext(DraftNaming);
  // Each source is a stable naming dependency supplied by the caller.
  const names = useMemo(() => new TextNames(), [draft, page, ...sources]);
  const name = useSyncExternalStore(names.subscribe, names.snapshot, names.snapshot);
  const keep = draft === undefined;
  const counted = !useContext(CachedNaming);
  useEffect(() => {
    names.hold(page, keep, counted);
  });
  useEffect(() => {
    const unsubscribe = page.onRestart(names.restart);
    return () => {
      unsubscribe();
      names.release();
    };
  }, [names, page]);
  const full = useSyncExternalStore(page.full.subscribe, page.full.any, page.full.any);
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
  return useMemo(() => ({ name, registry }), [name, registry]);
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
  // biome-ignore lint/correctness/useExhaustiveDependencies: `pathname` is the trigger, not a read
  useEffect(() => {
    page.restart();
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
