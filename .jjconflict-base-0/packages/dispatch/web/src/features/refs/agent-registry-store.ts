import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import {
  hashKey,
  type Query,
  type QueryCache,
  type QueryClient,
  type QueryStatus,
} from "@tanstack/react-query";

import { isAgentListRefilling } from "../../api/client";
import type { Agent, AgentStateRow } from "../../api/types";
import {
  type AgentRegistry,
  type AgentRow,
  type AgentState,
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

// Notify only at zero crossings, so adding names does not redraw readers of the polling mode.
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

/**
 * Kept names survive unmounts to avoid changing requests when rows scroll away.
 * Draft names leave with their last reader, so typed prefixes do not accumulate.
 * A route restart retains only mounted readers' names. The page cuts no set while any
 * `awaitHold` is unreleased: the poller's, from the route's commit to its passive restart, or a
 * restarted text reader's, until it has named what it draws at the new route or let its names go.
 * Batch notifications in a microtask so one commit adds all its names before a read begins.
 */
class RegistryPage extends Subscribed {
  readonly #held = new Map<string, number>();
  readonly #keeping = new Map<string, number>();
  #kept = new Set<string>();
  #values: string[] = [];
  #at = new Map<string, number>();
  #chunks: readonly (readonly string[])[] = [];
  // The chunk each value of the last cut is in: what `chunksOf` answers while a cut waits.
  #chunkOf = new Map<string, number>();
  #stale = false;
  #telling = false;
  #awaiting = 0;
  // Stable chunk arrays prevent external-store readers from seeing a change on every snapshot.
  #views = new Map<string, readonly (readonly string[])[]>();
  // The views the cut before this one answered (`chunksOf`).
  #earlierViews = new Map<string, readonly (readonly string[])[]>();
  // Readers of the polling mode must not subscribe to every change in page membership.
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

  /** A wait before the page's next cut: the poller's, from a route change's commit to its
   *  restart, and a text reader's, restarted there, until it has named what it draws at the new
   *  route or let its names go. So the first set read after the change holds each name still
   *  drawn and no name drawn only at the route before. */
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
      // A cut that left this reader's chunks as they were answers the array it answered before,
      // so a name joining another chunk draws no reader of this one again.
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

  /** Cuts a changed set only after every `awaitHold` is released: the poller's, from the route's
   *  commit to its passive restart, and each restarted text reader's hold of its new names. */
  #cut(): void {
    if (!this.#stale || this.#awaiting > 0) return;
    this.#stale = false;
    const chunks: (readonly string[])[] = [];
    for (let at = 0; at < this.#values.length; at += KNOWN_SESSIONS_MAX) {
      // Sorted after the cut, which leaves each name in its chunk, so one set of names is one
      // query key and one address in whatever order the page named them: a browser revalidates
      // only the address it cached.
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
  /** The rows of the last answer the value took (`#settle`), kept through a newer failure, so a
   *  session's title goes on naming it. */
  readonly rows: readonly AgentStateRow[] | undefined;
  readonly current: boolean;
  /** Why the newest read naming the value failed, kept until a newer read naming it answers,
   *  whatever time passes: a view that mounts or draws again in that window names the same
   *  reason as the views around it. */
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

// Null lists draw as empty lists, so they do not warrant a new snapshot.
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
    left.last_seen === right.last_seen &&
    sameValues(left.roles ?? [], right.roles ?? []) &&
    sameValues(left.capabilities ?? [], right.capabilities ?? [])
  );
}

class StatesSnapshot {
  #titles: ReadonlyMap<string, string> | undefined;
  /** The titles a snapshot before this one gave, which this one gives again while its own are
   *  the same, until it has given its own. */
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

  /** The titles of the sessions named by id: the same map as the snapshot before gave while they
   *  are the same, so a reader of titles alone is drawn again only when a title changes, never
   *  when a state does. */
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

  /** The titles this snapshot gave, else the ones it holds from before: what the next snapshot
   *  gives again while its own are the same. */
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

/**
 * Keep answers by value, not query: chunk membership and routes can change before a new answer.
 * The newest read sent decides each value, in whatever order the reads settle: a read sent before
 * the one whose settlement a value holds changes nothing for it, so a slow read neither hides nor
 * undoes a newer answer. A failure stands until a newer read answers; elapsed time cannot clear it.
 * Forget values only after both the query cache and page membership release them.
 */
class StatesLedger extends Subscribed {
  #snapshot = new StatesSnapshot(new Map());
  // The number of the read whose settlement each value holds (`nextRead`). It lives beside the
  // entries, not in them, so a newer read that answers the same row keeps the entry's identity.
  readonly #reads = new Map<string, number>();

  readonly snapshot = (): StatesSnapshot => this.#snapshot;

  /** The titles of the current snapshot (`StatesSnapshot.titles`). */
  readonly titles = (): ReadonlyMap<string, string> => this.#snapshot.titles();

  // Readers use only their value's row, so unchanged rows must retain their entry identity.
  answered(values: readonly string[], rows: readonly AgentStateRow[], read: number): void {
    this.#settle(values, read, (previous, value) =>
      previous?.current === true &&
      previous.failure === undefined &&
      (previous.rows === rows ||
        sameStateRow(valueRow(previous.rows, value), valueRow(rows, value)))
        ? previous
        : { current: true, failure: undefined, rows }
    );
  }

  failed(values: readonly string[], failure: Error, read: number): void {
    this.#settle(values, read, (previous) =>
      previous !== undefined && !previous.current && previous.failure === failure
        ? previous
        : { current: false, failure, rows: previous?.rows }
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

  // Equal numbers settle in arrival order, so the seed's success then failure of one query stand.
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

/** Why each client's full list last failed, kept until a read of it succeeds, whatever time
 *  passes: the query clears its own error while a later read is out, and a view that mounts or
 *  draws again in that window must name the same reason as the views around it. Keyed by the
 *  query itself, so the reason goes with the query it explains - when its client drops it, or the
 *  client goes - and a second client, another page's or another case's, reads nothing of this
 *  one's. The states reads keep theirs by value (`StatesLedger`). */
const failures = new WeakMap<Query, Error>();

/** The number of each query's read, taken as its fetch starts (`nextRead`), so a settlement
 *  carries when its read was sent, not when it landed. A retry is the same fetch and keeps the
 *  number. A query whose fetch started before its client's registry subscribed has none and
 *  counts as 0, sent before every numbered read. */
const sentReads = new WeakMap<Query, number>();
let readsSent = 0;

function nextRead(): number {
  readsSent += 1;
  return readsSent;
}

const AGENT_LIST_HASH = hashKey(agentsQuery().queryKey);

interface ClientRegistry {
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
  const values = chunkValues(query.queryKey);
  if (values === undefined) return;
  if (settled === "success" && Array.isArray(query.state.data)) {
    registry.ledger.answered(values, query.state.data as AgentStateRow[], read);
  } else if (settled === "error" && query.state.error !== null) {
    registry.ledger.failed(values, query.state.error, read);
  }
}

// Removing a query must not discard the last answer for a value still named by the page or cache.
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
 * One cache subscription owns settlement even when no hook is mounted.
 * The cache retains this registry for the client's lifetime, so it needs no separate unsubscribe.
 * Seed successes before failures so cached rows remain available after a failed read.
 * Seeded queries count as read 0. A write by hand (`setQueryData`) is the newest fact, so it takes
 * a number when it lands.
 */
function registryOf(client: QueryClient): ClientRegistry {
  const registry = registries.get(client);
  if (registry !== undefined) return registry;
  const made: ClientRegistry = { ledger: new StatesLedger(), page: new RegistryPage() };
  registries.set(client, made);
  const cache = client.getQueryCache();
  for (const query of cache.getAll()) {
    if (Array.isArray(query.state.data)) settleQuery(made, query, "success", 0);
    if (query.state.status === "error") settleQuery(made, query, "error", 0);
  }
  cache.subscribe((event) => {
    if (event.type === "removed") forgetUnnamed(made, cache, event.query);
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

/**
 * TanStack clears an initial error while retrying and returns to pending.
 * Keep the settled failure visible until success, rather than alternating failure and loading.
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

/** A listed row's own `state` decides: the listener judged it from the session's last
 *  registration, which is the one thing a list's membership cannot say, since both reads carry
 *  the unresponsive sessions beside the live ones. */
function rowState(row: AgentRow | undefined): AgentState {
  if (row === undefined) return "not-running";
  return row.state === "unresponsive" ? "unresponsive" : "running";
}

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
    const chunks = [...page.chunksOf(values)];
    const chunked = new Set(chunks.flat());
    // A route's hold can leave new names outside the last cut, but a press must read them too.
    const outside = values.filter((value) => !chunked.has(value));
    for (let at = 0; at < outside.length; at += KNOWN_SESSIONS_MAX) {
      // Sorted as the page sorts its own chunks, so these names too are one key and one address.
      chunks.push(outside.slice(at, at + KNOWN_SESSIONS_MAX).sort());
    }
    const answers = await Promise.all(
      chunks.map((chunk) => client.fetchQuery({ ...agentStatesQuery(chunk), staleTime: 0 }))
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

/** Sends the states read of `names` now, as a reader of them sends it once it has mounted: for a
 *  view whose draw waits on these names, from the press or the answer that says it will draw
 *  them, so that read goes out beside the view's own rather than after it. The names go in the
 *  page's set as a reader outside a draft keeps them, until the route changes, and each chunk
 *  holding them that has no answer and no read out is fetched with the client's defaults. It sends
 *  nothing where the registry has answered or failed for them, the poller asking again after a
 *  failure, or while a full-list reader is open, whose list answers every states reader. */
export function startAgentStatesRead(client: QueryClient, names: RegistryNames): void {
  const { ledger, page } = registryOf(client);
  const values = namesValues(names);
  if (values.length === 0 || page.full.any()) return;
  const registry = statesRegistry(ledger.snapshot(), values);
  if (registry.known || registry.isError) return;
  const release = page.name(values, true);
  for (const chunk of page.chunksOf(values)) {
    const options = client.defaultQueryOptions(agentStatesQuery(chunk));
    const state = client.getQueryState(options.queryKey);
    if (state !== undefined && (state.data !== undefined || state.fetchStatus !== "idle")) continue;
    void client
      .getQueryCache()
      .build(client, options)
      .fetch(options)
      .catch(() => {});
  }
  release();
}

// Restart generations only for changed sources or routes, so memoized text recollects names once.
class TextNames extends Subscribed {
  readonly #page: RegistryPage;
  // Outside a draft, its names stay in the page's set past the reader until the route changes
  // (`DraftNaming`).
  readonly #keep: boolean;
  readonly #pending = new Set<string>();
  readonly #held = new Set<string>();
  #releases: (() => void)[] = [];
  // The names of the generation before a route restart, held (not kept) until the reader's next
  // hold has named what it draws at the new route, and the page's cut that waits on that hold.
  #retired: (() => void)[] = [];
  #awaited: (() => void) | undefined;
  #uncount: (() => void) | undefined;
  // How the host's hold of this generation counted its names, once it has run (`#holdLater`).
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

  /** A component under the host can render without it, as a list that folds by its own state
   *  does, and no effect of the host follows: what a render of this generation names after the
   *  host's hold of it is held on a microtask, kept and counted as that hold was. Before that
   *  hold, and from a render of a generation before, the host's next hold takes the names. */
  #holdLater(): void {
    if (this.#counted === undefined || this.#holdQueued) return;
    this.#holdQueued = true;
    queueMicrotask(() => {
      this.#holdQueued = false;
      if (this.#counted !== undefined) this.hold(this.#name, this.#counted);
    });
  }

  /** Holds the names collected since the last hold in the page's set. */
  #take(): void {
    if (this.#pending.size === 0) return;
    const sessions = [...this.#pending];
    this.#pending.clear();
    for (const session of sessions) this.#held.add(session);
    const values = namesValues({ sessions });
    if (values.length > 0) this.#releases.push(this.#page.name(values, this.#keep));
  }

  /** A route change: the names held so far stay in the page's set, no longer kept, and the page
   *  cuts no new set until the reader's next hold names what it draws now. A name it still draws
   *  so never leaves the set, which would send a read of the smaller set and then one of the whole
   *  set again; a name it no longer draws leaves at that hold, before any read can name it. */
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

  /** Holds what the render that used `name` collected. A render before the latest restart used the
   *  name of the generation before: its hold leaves the count and that restart's wait as they are,
   *  for the render with the new name to settle. The hold of this generation says how a name
   *  collected after it is held (`#holdLater`). */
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

  /** Ends the wait of a restart: the names before it go, and the page may cut again. */
  #settle(): void {
    for (const release of this.#retired) release();
    this.#retired = [];
    this.#awaited?.();
    this.#awaited = undefined;
  }

  /** Lets every name and the count go, to be held and counted again by a mount that follows
   *  (StrictMode's second one). */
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
