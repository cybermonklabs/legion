import type { Agent, AgentStateRow } from "@legion/contracts";
import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import {
  hashKey,
  type Query,
  type QueryCache,
  type QueryClient,
  type QueryStatus,
} from "@tanstack/react-query";
import { type AgentStatesRead, isAgentListRefilling } from "../../api/client";
import {
  type AgentRegistry,
  type AgentRow,
  type AgentState,
  agentAbsenceQuery,
  agentStatesQuery,
  agentsQuery,
  chunkValues,
  EMPTY_AGENTS,
  namesValues,
  type RegistryNames,
  ROLE,
  registeredAgent,
  registeredTitle,
  registryLookup,
  SESSION,
  sameValues,
} from "./agent-registry-data";
import { sessionOfAddress } from "./party-mention";
import { roleHolders } from "./role-holders";

interface PollState {
  readonly chunks: readonly (readonly string[])[];
  readonly full: boolean;
  readonly states: boolean;
}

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

class ReaderCount extends Subscribed {
  #count = 0;

  readonly any = (): boolean => this.#count > 0;

  adjust(by: number): void {
    const was = this.any();
    this.#count += by;
    if (this.any() !== was) this.notify();
  }
}

function countDown(counts: Map<string, number>, value: string): void {
  const count = (counts.get(value) ?? 1) - 1;
  if (count > 0) counts.set(value, count);
  else counts.delete(value);
}

class RegistryPage extends Subscribed {
  readonly #held = new Map<string, number>();
  readonly #keeping = new Map<string, number>();
  #kept = new Set<string>();
  #values: string[] = [];
  #at = new Map<string, number>();
  #chunks: readonly (readonly string[])[] = [];
  #chunkOf = new Map<string, number>();
  #stale = false;
  #telling = false;
  #awaiting = 0;
  #views = new Map<string, readonly (readonly string[])[]>();
  #earlierViews = new Map<string, readonly (readonly string[])[]>();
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

  awaitHold(): () => void {
    this.#awaiting += 1;
    let done = false;
    return () => {
      if (done) return;
      done = true;
      this.#awaiting -= 1;
      if (this.#awaiting === 0 && this.#stale) this.#tell();
    };
  }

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

  restart(): void {
    for (const restart of this.#restarting) restart();
    this.#kept = new Set(this.#keeping.keys());
    this.#hold((value) => this.#held.has(value));
  }

  count(kind: "full" | "states"): () => void {
    this.#adjust(kind, 1);
    let uncounted = false;
    return () => {
      if (uncounted) return;
      uncounted = true;
      this.#adjust(kind, -1);
    };
  }

  holds(value: string): boolean {
    return this.#at.has(value);
  }

  chunksOf(values: readonly string[]): readonly (readonly string[])[] {
    this.#cut();
    const indices = new Set<number>();
    for (const value of values) {
      const index = this.#chunkOf.get(value);
      if (index !== undefined) indices.add(index);
    }
    const ordered = [...indices].sort((left, right) => left - right);
    const view = ordered.join(",");
    let chunks = this.#views.get(view);
    if (chunks === undefined) {
      const next = ordered.map((index) => this.#chunks[index] ?? []);
      const earlier = this.#earlierViews.get(view);
      chunks =
        earlier?.length === next.length && earlier.every((chunk, index) => chunk === next[index])
          ? earlier
          : next;
      this.#views.set(view, chunks);
    }
    return chunks;
  }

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
    this.#tell();
  }

  #tell(): void {
    if (this.#telling) return;
    this.#telling = true;
    queueMicrotask(() => {
      this.#telling = false;
      this.notify();
    });
  }

  #cut(): void {
    if (!this.#stale || this.#awaiting > 0) return;
    this.#stale = false;
    const chunks: (readonly string[])[] = [];
    for (let at = 0; at < this.#values.length; at += KNOWN_SESSIONS_MAX) {
      const next = this.#values.slice(at, at + KNOWN_SESSIONS_MAX).sort();
      const previous = this.#chunks[chunks.length];
      chunks.push(previous !== undefined && sameValues(previous, next) ? previous : next);
    }
    const kept = chunks.length === this.#chunks.length;
    if (kept && chunks.every((chunk, index) => chunk === this.#chunks[index])) return;
    this.#chunks = chunks;
    this.#chunkOf = new Map(chunks.flatMap((chunk, index) => chunk.map((value) => [value, index])));
    this.#earlierViews = this.#views;
    this.#views = new Map();
    this.#poll = { ...this.#poll, chunks };
  }
}

interface StatesEntry {
  readonly absenceUnknown: boolean | undefined;
  readonly rows: readonly AgentStateRow[] | undefined;
  readonly current: boolean;
  readonly failure: Error | undefined;
}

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

function sameStateRow(left: AgentStateRow | undefined, right: AgentStateRow | undefined): boolean {
  if (left === undefined || right === undefined) return left === right;
  return (
    left.session_id === right.session_id &&
    left.title === right.title &&
    left.dir === right.dir &&
    left.machine_id === right.machine_id &&
    left.host === right.host &&
    left.machine_label === right.machine_label &&
    left.state === right.state &&
    left.from_record === right.from_record &&
    left.last_seen === right.last_seen &&
    left.held_messages?.count === right.held_messages?.count &&
    left.held_messages?.reason === right.held_messages?.reason &&
    sameValues(left.roles ?? [], right.roles ?? []) &&
    sameValues(left.capabilities ?? [], right.capabilities ?? [])
  );
}

class StatesSnapshot {
  #titles: ReadonlyMap<string, string> | undefined;
  #earlier: ReadonlyMap<string, string> | undefined;

  constructor(
    readonly entries: ReadonlyMap<string, StatesEntry>,
    earlier?: ReadonlyMap<string, string>
  ) {
    this.#earlier = earlier;
  }

  entry(value: string): StatesEntry | undefined {
    return this.entries.get(value);
  }

  session(sessionId: string): StatesEntry | undefined {
    return this.entries.get(SESSION + sessionId);
  }

  titles(): ReadonlyMap<string, string> {
    if (this.#titles === undefined) {
      const titles = new Map<string, string>();
      for (const [value, entry] of this.entries) {
        const sessionId = sessionOfAddress(value);
        if (sessionId === undefined) continue;
        const row = registeredAgent(entry.rows, sessionId);
        if (row !== undefined) titles.set(sessionId, row.title);
      }
      const earlier = this.#earlier;
      this.#titles = earlier !== undefined && sameTitles(earlier, titles) ? earlier : titles;
      this.#earlier = undefined;
    }
    return this.#titles;
  }

  lastTitles(): ReadonlyMap<string, string> | undefined {
    return this.#titles ?? this.#earlier;
  }
}

function sameTitles(
  left: ReadonlyMap<string, string>,
  right: ReadonlyMap<string, string>
): boolean {
  if (left.size !== right.size) return false;
  for (const [sessionId, title] of left) {
    if (right.get(sessionId) !== title) return false;
  }
  return true;
}

class StatesLedger extends Subscribed {
  #snapshot = new StatesSnapshot(new Map());
  readonly #reads = new Map<string, number>();

  readonly snapshot = (): StatesSnapshot => this.#snapshot;

  readonly titles = (): ReadonlyMap<string, string> => this.#snapshot.titles();

  answered(
    values: readonly string[],
    { absenceUnknown, rows }: AgentStatesRead,
    read: number
  ): void {
    this.#settle(values, read, (previous, value) =>
      previous?.current === true &&
      previous.failure === undefined &&
      previous.absenceUnknown === absenceUnknown &&
      (previous.rows === rows ||
        sameStateRow(valueRow(previous.rows, value), valueRow(rows, value)))
        ? previous
        : { absenceUnknown, current: true, failure: undefined, rows }
    );
  }

  failed(values: readonly string[], failure: Error, read: number): void {
    this.#settle(values, read, (previous) =>
      previous !== undefined && !previous.current && previous.failure === failure
        ? previous
        : {
            absenceUnknown: previous?.absenceUnknown,
            current: false,
            failure,
            rows: previous?.rows,
          }
    );
  }

  forget(values: readonly string[]): void {
    let entries: Map<string, StatesEntry> | undefined;
    for (const value of values) {
      if (!this.#snapshot.entries.has(value)) continue;
      this.#reads.delete(value);
      entries ??= new Map(this.#snapshot.entries);
      entries.delete(value);
    }
    if (entries === undefined) return;
    this.#snapshot = new StatesSnapshot(entries, this.#snapshot.lastTitles());
    this.notify();
  }

  #settle(
    values: readonly string[],
    read: number,
    next: (previous: StatesEntry | undefined, value: string) => StatesEntry
  ): void {
    let entries: Map<string, StatesEntry> | undefined;
    for (const value of values) {
      if ((this.#reads.get(value) ?? 0) > read) continue;
      this.#reads.set(value, read);
      const previous = this.#snapshot.entry(value);
      const entry = next(previous, value);
      if (entry === previous) continue;
      entries ??= new Map(this.#snapshot.entries);
      entries.set(value, entry);
    }
    if (entries === undefined) return;
    this.#snapshot = new StatesSnapshot(entries, this.#snapshot.lastTitles());
    this.notify();
  }
}

class AbsenceWord extends Subscribed {
  #unknown: boolean | undefined;

  readonly unknown = (): boolean | undefined => this.#unknown;

  settle(unknown: boolean | undefined): void {
    if (this.#unknown === unknown) return;
    this.#unknown = unknown;
    this.notify();
  }
}

const failures = new WeakMap<Query, Error>();

const sentReads = new WeakMap<Query, number>();
let readsSent = 0;

function nextRead(): number {
  readsSent += 1;
  return readsSent;
}

const AGENT_LIST_HASH = hashKey(agentsQuery().queryKey);
const AGENT_ABSENCE_HASH = hashKey(agentAbsenceQuery().queryKey);

interface ClientRegistry {
  readonly absence: AbsenceWord;
  readonly ledger: StatesLedger;
  readonly page: RegistryPage;
}

const registries = new WeakMap<QueryClient, ClientRegistry>();

function settleQuery(
  registry: ClientRegistry,
  query: Query,
  settled: "error" | "success",
  read: number
): void {
  if (query.queryHash === AGENT_LIST_HASH) {
    if (settled === "error" && query.state.error !== null) failures.set(query, query.state.error);
    else if (settled === "success") failures.delete(query);
    return;
  }
  if (query.queryHash === AGENT_ABSENCE_HASH) {
    registry.absence.settle(settled === "error" || query.state.data === true);
    return;
  }
  const values = chunkValues(query.queryKey);
  if (values === undefined) return;
  if (settled === "success" && query.state.data !== undefined) {
    registry.ledger.answered(values, query.state.data as AgentStatesRead, read);
  } else if (settled === "error" && query.state.error !== null) {
    registry.ledger.failed(values, query.state.error, read);
  }
}

function forgetRemoved(registry: ClientRegistry, cache: QueryCache, removed: Query): void {
  if (removed.queryHash === AGENT_ABSENCE_HASH) registry.absence.settle(undefined);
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

function registryOf(client: QueryClient): ClientRegistry {
  const registry = registries.get(client);
  if (registry !== undefined) return registry;
  const made: ClientRegistry = {
    absence: new AbsenceWord(),
    ledger: new StatesLedger(),
    page: new RegistryPage(),
  };
  registries.set(client, made);
  const cache = client.getQueryCache();
  for (const query of cache.getAll()) {
    if (query.state.data !== undefined) settleQuery(made, query, "success", 0);
    if (query.state.status === "error") settleQuery(made, query, "error", 0);
  }
  cache.subscribe((event) => {
    if (event.type === "removed") forgetRemoved(made, cache, event.query);
    if (event.type !== "updated") return;
    const { action, query } = event;
    if (action.type === "fetch") sentReads.set(query, nextRead());
    if (action.type !== "error" && action.type !== "success") return;
    const manual = action.type === "success" && action.manual === true;
    settleQuery(made, query, action.type, manual ? nextRead() : (sentReads.get(query) ?? 0));
  });
  return made;
}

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

function rowState(row: AgentRow | undefined, absenceUnknown: boolean | undefined): AgentState {
  if (row !== undefined && row.state !== "unresponsive") return "running";
  if (absenceUnknown !== false) return "unknown";
  return row === undefined ? "not-running" : "unresponsive";
}

function listRegistry(
  agents: readonly Agent[] | undefined,
  settled: Settled,
  absenceUnknown: boolean | undefined
): AgentRegistry {
  const lookup = registryLookup(agents ?? EMPTY_AGENTS);
  return {
    absenceUnknown: settled.current ? absenceUnknown : undefined,
    failure: settled.isError ? settled.failure : undefined,
    isError: settled.isError,
    known: settled.current,
    lastSeen: (sessionId) => lookup.byId.get(sessionId)?.last_seen,
    refilling: settled.refilling,
    rows: agents,
    state: (sessionId) =>
      settled.current ? rowState(lookup.byId.get(sessionId), absenceUnknown) : "unknown",
    title: (sessionId) => registeredTitle(agents, sessionId),
    titles: lookup.titles,
  };
}

function statesRegistry(states: StatesSnapshot, values: readonly string[]): AgentRegistry {
  let known = true;
  let absenceUnknown = false;
  let failure: Error | undefined;
  let answered = false;
  const rows: AgentRow[] = [];
  const listed = new Set<string>();
  for (const value of values) {
    const entry = states.entry(value);
    if (entry?.current !== true) known = false;
    else if (entry.absenceUnknown === true) absenceUnknown = true;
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
    absenceUnknown: known ? absenceUnknown : undefined,
    failure,
    isError,
    known,
    lastSeen: (sessionId) =>
      registeredAgent(states.session(sessionId)?.rows, sessionId)?.last_seen ?? undefined,
    refilling: isError && isAgentListRefilling(failure),
    rows: answered ? rows : undefined,
    state: (sessionId) => {
      const entry = states.session(sessionId);
      return entry?.current === true
        ? rowState(registeredAgent(entry.rows, sessionId), entry.absenceUnknown)
        : "unknown";
    },
    title: (sessionId) => registeredTitle(states.session(sessionId)?.rows, sessionId),
    titles: states.titles(),
  };
}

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
    const chunks = [...page.chunksOf(values)];
    const chunked = new Set(chunks.flat());
    const outside = values.filter((value) => !chunked.has(value));
    for (let at = 0; at < outside.length; at += KNOWN_SESSIONS_MAX) {
      chunks.push(outside.slice(at, at + KNOWN_SESSIONS_MAX).sort());
    }
    const answers = await Promise.all(
      chunks.map((chunk) => client.fetchQuery({ ...agentStatesQuery(chunk), staleTime: 0 }))
    );
    const rows = new Map<string, AgentRow>();
    for (const answer of answers) {
      for (const row of answer.rows) rows.set(row.session_id, row);
    }
    return [...rows.values()];
  } finally {
    release();
  }
}

class TextNames extends Subscribed {
  readonly #page: RegistryPage;
  readonly #keep: boolean;
  readonly #pending = new Set<string>();
  readonly #held = new Set<string>();
  #releases: (() => void)[] = [];
  #retired: (() => void)[] = [];
  #awaited: (() => void) | undefined;
  #uncount: (() => void) | undefined;
  #counted: boolean | undefined;
  #holdQueued = false;
  #name = this.#makeName();

  constructor(page: RegistryPage, keep: boolean) {
    super();
    this.#page = page;
    this.#keep = keep;
  }

  readonly snapshot = (): ((sessionId: string) => void) => this.#name;

  #makeName(): (sessionId: string) => void {
    const name = (sessionId: string) => {
      if (this.#held.has(sessionId)) return;
      this.#pending.add(sessionId);
      if (name === this.#name) this.#holdLater();
    };
    return name;
  }

  #holdLater(): void {
    if (this.#counted === undefined || this.#holdQueued) return;
    this.#holdQueued = true;
    queueMicrotask(() => {
      this.#holdQueued = false;
      if (this.#counted !== undefined) this.hold(this.#name, this.#counted);
    });
  }

  #take(): void {
    if (this.#pending.size === 0) return;
    const sessions = [...this.#pending];
    this.#pending.clear();
    for (const session of sessions) this.#held.add(session);
    const values = namesValues({ sessions });
    if (values.length > 0) this.#releases.push(this.#page.name(values, this.#keep));
  }

  readonly restart = (): void => {
    this.#awaited ??= this.#page.awaitHold();
    const values = namesValues({ sessions: [...this.#held] });
    if (values.length > 0) this.#retired.push(this.#page.name(values, false));
    for (const release of this.#releases) release();
    this.#releases = [];
    this.#held.clear();
    this.#pending.clear();
    this.#counted = undefined;
    this.#name = this.#makeName();
    this.notify();
  };

  hold(name: (sessionId: string) => void, counted: boolean): void {
    this.#take();
    if (name !== this.#name) return;
    this.#counted = counted;
    if (counted && this.#releases.length > 0) this.#uncount ??= this.#page.count("states");
    else {
      this.#uncount?.();
      this.#uncount = undefined;
    }
    this.#settle();
  }

  #settle(): void {
    for (const release of this.#retired) release();
    this.#retired = [];
    this.#awaited?.();
    this.#awaited = undefined;
  }

  release(): void {
    this.#uncount?.();
    this.#uncount = undefined;
    for (const release of this.#releases) release();
    this.#releases = [];
    this.#counted = undefined;
    this.#settle();
    for (const session of this.#held) this.#pending.add(session);
    this.#held.clear();
  }
}

export {
  listRegistry,
  listSettled,
  RegistryPage,
  registryOf,
  type StatesLedger,
  type StatesSnapshot,
  statesRegistry,
  TextNames,
};
