import {
  type QueryClient,
  QueryObserver,
  type RefetchOptions,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  createContext,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useSyncExternalStore,
} from "react";
import { useLocation } from "react-router-dom";

import type { Agent } from "../../api/types";
import {
  type AgentRegistry,
  type AgentRow,
  agentStatesQuery,
  agentsQuery,
  EMPTY_AGENTS,
  namesValues,
  type RegistryNames,
  registryLookup,
  sameValues,
  titleIn,
} from "./agent-registry-data";
import {
  listRegistry,
  listSettled,
  type RegistryPage,
  registryOf,
  type StatesLedger,
  type StatesSnapshot,
  statesRegistry,
  TextNames,
} from "./agent-registry-store";
import { ReferenceReadsHeld } from "./reference-reads-held";

export {
  type AgentRegistry,
  type AgentRow,
  type AgentState,
  addressNames,
  agentStatesQuery,
  agentsQuery,
  chunkNames,
  EMPTY_AGENTS,
  namesValues,
  type RegistryNames,
  registeredAgent,
  registeredTitle,
} from "./agent-registry-data";
export { readAgentStates, startAgentStatesRead } from "./agent-registry-store";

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
 * changes none. Each chunk is asked with its values sorted, so one set of names is one request
 * whatever order the page named them in. Its answer holds a live session's state with no
 * `last_seen`, so a heartbeat changes no answer. An Inbox open, whose completion waits for the
 * registry to settle for the sessions its bylines in view name (`useRegistrySettled`), names the
 * sessions its result will draw and sends their read before the bylines mount, at the press or at
 * the answer that says what the result will draw (`startAgentStatesRead`), unless a full-list
 * reader is open, whose read then answers for them.
 *
 * The full list (`GET /api/v1/agents`, `useAgentRows`) is read only by a reader of every session -
 * the Agents page, the machines' pages, the pickers and the compose dialogs - and only while it is
 * open. While one is, no chunk is read, and every states reader reads its state from the full list
 * once it has answered, so no page sends both reads.
 *
 * A reader under a hold (`ReferenceReadsHeld`: a card far off the screen in a long list) names
 * nothing, counts with no poll and asks no read, and reads what the client holds as it renders
 * without following it; once the hold ends it names, reads and follows as a mount does
 * (`useAgentRegistry`).
 *
 * `AgentRegistryPoller`, mounted once in the app shell, refreshes each chunk every 15 s while a
 * states reader is mounted, and the full list instead while a full-list reader is. A reader never
 * polls on its own: TanStack runs one interval per observer, so N readers mounted at different
 * times would fetch up to N times per 15 s. The poller keeps TanStack's default of not polling a
 * hidden tab.
 */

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

/** `names`' values, the same array while they stay the same: a host builds its names anew on
 *  each render. */
function useNamedValues(names: RegistryNames): readonly string[] {
  const values = namesValues(names);
  const kept = useRef(values);
  if (!sameValues(kept.current, values)) kept.current = values;
  return kept.current;
}

/** The names a held reader puts in the page's set: none. */
const NO_VALUES: readonly string[] = [];

/** What a held reader (`ReferenceReadsHeld`) subscribes to a store with: nothing, so it reads the
 *  store as it renders and follows none of its changes. When the hold ends React subscribes it with
 *  the store's own subscribe, and draws it again where the store changed meanwhile. */
function followNothing(): () => void {
  return () => {};
}

// Register after commit so all readers mounted by that commit join before the first chunk read.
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
 *  they draw nothing, and the reader keeps them outside its render: each card a long page draws
 *  brings names that cut the page's chunks again, which would otherwise draw every name reader
 *  of the page at each cut. The first chunks are taken on a microtask, after every reader of the
 *  commit has named its values, so they share one read. A `held` reader keeps no observer and
 *  asks nothing; it takes them as the hold ends, which asks what a mount asks. */
function useStatesReads(
  page: RegistryPage,
  values: readonly string[],
  enabled: boolean,
  held: boolean
): void {
  const client = useQueryClient();
  useEffect(() => {
    if (held) return;
    // Each chunk's observer, by the chunk the page cut: a cut keeps an unchanged chunk's array.
    const reads = new Map<readonly string[], () => void>();
    let following = true;
    const follow = () => {
      if (!following) return;
      const chunks = page.chunksOf(values);
      for (const [chunk, stop] of reads) {
        if (chunks.includes(chunk)) continue;
        stop();
        reads.delete(chunk);
      }
      for (const chunk of chunks) {
        if (reads.has(chunk)) continue;
        // A full-list reader counted in this commit tells the page before this reader draws
        // again with `enabled` off, so the page is asked here too: no page sends both reads.
        const observer = new QueryObserver(client, {
          ...agentStatesQuery(chunk),
          enabled: enabled && !page.full.any(),
          notifyOnChangeProps: [],
          refetchOnMount: false,
          retryOnMount: false,
        });
        reads.set(
          chunk,
          observer.subscribe(() => {})
        );
      }
    };
    const unfollow = page.subscribe(follow);
    queueMicrotask(follow);
    return () => {
      following = false;
      unfollow();
      for (const stop of reads.values()) stop();
    };
  }, [client, enabled, held, page, values]);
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
 *
 * Under a hold (`ReferenceReadsHeld`: a card far off the screen in a long list) the reader names
 * nothing - its sessions and roles stay out of the page's set - counts with no poll and asks no
 * read. It reads the states and the full list the client holds as it renders and follows neither,
 * so a session a read has answered is named and drawn in its state, and one no read has answered
 * stays `unknown`, never missing. Once the hold ends it names, counts, reads and follows as a
 * mount does. Every byline's `AgentName` and every `useAgentText` of a card reads the registry,
 * so on the largest issue's Conversation every name of a thousand cards would enter the page's
 * set as the cards are drawn, and each answer would draw them all again, in one task.
 */
export function useAgentRegistry(
  names: RegistryNames,
  enabled = true,
  naming: Naming = {}
): AgentRegistry {
  const client = useQueryClient();
  const { ledger, page } = registryOf(client);
  const held = useContext(ReferenceReadsHeld);
  const values = useNamedValues(names);
  const draft = useContext(DraftNaming);
  useRegistryPolling(page, held ? NO_VALUES : values, enabled, naming.keep ?? draft === undefined);
  const full = useSyncExternalStore(
    held ? followNothing : page.full.subscribe,
    page.full.any,
    page.full.any
  );
  useStatesReads(page, values, enabled && !full, held);
  const { data, error, errorUpdateCount, status } = useQuery({
    ...agentsQuery(),
    enabled: enabled && full,
    refetchOnMount: false,
    retryOnMount: false,
    subscribed: !held,
  });
  const statesOf = useMemo(() => readerStates(ledger, values), [ledger, values]);
  const states = useSyncExternalStore(held ? followNothing : ledger.subscribe, statesOf, statesOf);
  const settled = listSettled(client, { error, errorUpdateCount, status });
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

/**
 * The registry for `names` (`useAgentRegistry`), and whether it has settled for them: they name
 * nothing, every read naming them has answered, or one of those reads has failed - its first
 * failed attempt is enough, since a retry waits out the server's `Retry-After` and what it would
 * bring is not waited for. Only the reads of the chunks holding `names` count, so a reader of one
 * session, as a byline is, is not settled by a failed chunk that does not hold it. With `follow`
 * false, or once a read has answered, the reader does not follow failed attempts.
 */
export function useRegistrySettled(
  names: RegistryNames,
  follow = true
): { readonly registry: AgentRegistry; readonly settled: boolean } {
  const client = useQueryClient();
  const { page } = registryOf(client);
  const registry = useAgentRegistry(names);
  const values = useNamedValues(names);
  const answered = values.length === 0 || registry.known || registry.isError;
  const following = follow && !answered;
  const attemptFailed = () => {
    if (!following) return false;
    if (page.full.any()) {
      return (client.getQueryState(agentsQuery().queryKey)?.fetchFailureCount ?? 0) > 0;
    }
    return page
      .chunksOf(values)
      .some(
        (chunk) =>
          (client.getQueryState(agentStatesQuery(chunk).queryKey)?.fetchFailureCount ?? 0) > 0
      );
  };
  const failed = useSyncExternalStore(
    following ? client.getQueryCache().subscribe : followNothing,
    attemptFailed,
    attemptFailed
  );
  return { registry, settled: answered || failed };
}

/**
 * The ledger's snapshots as a reader of `values` follows them: the snapshot it gave last, while
 * the entries of `values` stay as they were in it. A reader draws its own sessions' and roles'
 * states, rows and titles, each read from those entries, so a states read that changes another
 * session's entry, or names a session for the first time, draws it again no more than it draws a
 * name that names none of them. Its `state`, `title` and `lastSeen` of a session it does not name
 * answer from that snapshot: a reader names every session it draws.
 */
function readerStates(ledger: StatesLedger, values: readonly string[]): () => StatesSnapshot {
  let kept: StatesSnapshot | undefined;
  return () => {
    const next = ledger.snapshot();
    if (kept === undefined || values.some((value) => kept?.entry(value) !== next.entry(value))) {
      kept = next;
    }
    return kept;
  };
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

/** The rows of the sessions and roles `names` draws as the client holds them now, where the read
 *  they come from is current, else undefined: the `agents` `useAgentStates` gives while it calls
 *  them `current`, for a store seeded before that reader mounts (`tab-values.ts`). While a
 *  full-list reader is open and the full list holds rows or has failed, they come from the full
 *  list, as `useAgentRegistry`'s do: its rows where its latest read succeeded, else undefined,
 *  a retry still out after a failure included. Otherwise they are the states reads'. It reads
 *  nothing and holds no name. */
export function cachedAgentStates(
  client: QueryClient,
  names: RegistryNames
): readonly AgentRow[] | undefined {
  const { ledger, page } = registryOf(client);
  if (page.full.any()) {
    const listed = client.getQueryState<readonly Agent[]>(agentsQuery().queryKey);
    if (listed !== undefined) {
      const { current, isError } = listSettled(client, listed);
      if (listed.data !== undefined || isError) return current ? listed.data : undefined;
    }
  }
  const registry = statesRegistry(ledger.snapshot(), namesValues(names));
  return registry.known ? (registry.rows ?? EMPTY_AGENTS) : undefined;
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

/**
 * The titles the page's source holds: the full list while a full-list reader is open and it has
 * answered, else what the states reads last listed for each session named by id. It reads nothing
 * and holds no name, so a title it gives stays current only while another reader holds that
 * session in the page's set. Under a hold (`ReferenceReadsHeld`) it reads that source as it
 * renders and follows none of its changes until the hold ends.
 *
 * From the states reads, a reader is drawn again only when a title it looked up changes, or any
 * title once it went through all of them (`TitlesFollow`): every body on a page reads titles, so
 * renaming one agent, or the first answer for agents the page names now, draws only the bodies
 * that name them. From the full list it is drawn again at each answer of the list.
 */
export function useRegistryTitles(): Pick<AgentRegistry, "title" | "titles"> {
  const client = useQueryClient();
  const { ledger, page } = registryOf(client);
  const held = useContext(ReferenceReadsHeld);
  const full = useSyncExternalStore(
    held ? followNothing : page.full.subscribe,
    page.full.any,
    page.full.any
  );
  const listed = useQuery({ ...agentsQuery(), enabled: false, subscribed: !held }).data;
  const follow = useMemo(() => new TitlesFollow(ledger.titles), [ledger]);
  const version = useSyncExternalStore(
    held ? followNothing : ledger.subscribe,
    follow.version,
    follow.version
  );
  const fromStates = follow.viewAt(version);
  return useMemo(
    () => (full && listed !== undefined ? sourceTitles(registryLookup(listed).titles) : fromStates),
    [fromStates, full, listed]
  );
}

/**
 * What one reader of titles has drawn from the states reads, and so what it follows: each session
 * whose title it looked up, and every title once it went through them all (`size`, `keys`, a
 * walk), as a reader that shows every agent does. Each lookup reads the titles as the ledger holds
 * them then, so a render for any reason draws current titles; `version` moves only when a title
 * the reader looked up changed, which is when React draws it again.
 */
class TitlesFollow {
  readonly #source: () => ReadonlyMap<string, string>;
  readonly #looked = new Set<string>();
  #every = false;
  #seen: ReadonlyMap<string, string> | undefined;
  #version = 0;
  #view:
    | { readonly at: number; readonly titles: Pick<AgentRegistry, "title" | "titles"> }
    | undefined;

  constructor(source: () => ReadonlyMap<string, string>) {
    this.#source = source;
  }

  readonly version = (): number => {
    const now = this.#source();
    const seen = this.#seen;
    if (seen === now) return this.#version;
    if (
      seen !== undefined &&
      (this.#every ||
        [...this.#looked].some((sessionId) => seen.get(sessionId) !== now.get(sessionId)))
    ) {
      this.#version += 1;
    }
    this.#seen = now;
    return this.#version;
  };

  /** The titles as the reader takes them at `version`: one object per version, so what a reader
   *  builds from them is built again exactly when it is drawn again. */
  viewAt(version: number): Pick<AgentRegistry, "title" | "titles"> {
    if (this.#view?.at === version) return this.#view.titles;
    const looked = (sessionId: string): string | undefined => {
      this.#looked.add(sessionId);
      return this.#source().get(sessionId);
    };
    const every = (): ReadonlyMap<string, string> => {
      this.#every = true;
      return this.#source();
    };
    const titles: ReadonlyMap<string, string> = {
      entries: () => every().entries(),
      forEach: (each, thisArg) => every().forEach(each, thisArg),
      get: looked,
      has: (sessionId) => looked(sessionId) !== undefined,
      keys: () => every().keys(),
      get size() {
        return every().size;
      },
      values: () => every().values(),
      [Symbol.iterator]: () => every()[Symbol.iterator](),
    };
    const view = sourceTitles(titles);
    this.#view = { at: version, titles: view };
    return view;
  }
}

/** The registry's titles over `titles`, the title of a session by `registeredTitle`'s rule. */
function sourceTitles(
  titles: ReadonlyMap<string, string>
): Pick<AgentRegistry, "title" | "titles"> {
  return { title: (sessionId: string) => titleIn(titles, sessionId), titles };
}

/** The titles `useRegistryTitles` gives, as the client holds them at the call: for a caller that
 *  names a session once, as a press is made, and draws no name. It follows none of their changes,
 *  so a title that changes draws nothing of its caller again. */
export function registryTitlesNow(client: QueryClient): Pick<AgentRegistry, "title" | "titles"> {
  const { ledger, page } = registryOf(client);
  const listed = page.full.any()
    ? client.getQueryData<readonly Agent[]>(agentsQuery().queryKey)
    : undefined;
  return sourceTitles(listed === undefined ? ledger.titles() : registryLookup(listed).titles);
}

/**
 * The page's titles (`useRegistryTitles`) and `name`, which puts a session a text resolves into
 * the page's set (held there as `DraftNaming` says): collected while rendering and registered
 * after the commit, or, where a component under the host renders without it (a list that folds by
 * its own state), on a microtask after that render, so a session a page names only in text keeps
 * its current title whichever component draws it. It reads nothing itself; outside
 * `CachedNaming`, while it holds a name it is a states reader of the poller's (`TextNames`), so
 * the shell's poller reads the chunk holding that name and refreshes it at the page's one cadence
 * even where nothing else on the page draws a state, and reads no chunk while a full-list reader
 * is open. `CachedNaming` keeps explicit cache-only consumers passive. `name` is a new function at
 * each naming generation: a change of `sources` or of `DraftNaming`, and a route change.
 *
 * Under a hold (`ReferenceReadsHeld`) it holds no name and counts with no poll, and no route
 * change waits for it (`TextNames.restart`): what a render resolves is collected and held once the
 * hold ends, as a mount holds it, and the titles meanwhile are those the client already holds.
 */
export function useAgentTitles(...sources: readonly [unknown, ...unknown[]]): {
  readonly name: (sessionId: string) => void;
  readonly registry: Pick<AgentRegistry, "title" | "titles">;
} {
  const client = useQueryClient();
  const { page } = registryOf(client);
  const held = useContext(ReferenceReadsHeld);
  const draft = useContext(DraftNaming);
  const names = useMemo(() => new TextNames(page, draft === undefined), [draft, page, ...sources]);
  const name = useSyncExternalStore(names.subscribe, names.snapshot, names.snapshot);
  const counted = !useContext(CachedNaming);
  useEffect(() => {
    if (!held) names.hold(name, counted);
  });
  useEffect(() => {
    if (held) return;
    const unsubscribe = page.onRestart(names.restart);
    return () => {
      unsubscribe();
      names.release();
    };
  }, [held, names, page]);
  const registry = useRegistryTitles();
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
  // The restart waits for the passive effects, where the route before's readers let their names
  // go. A render at the new route names with the generation before it, and where the route
  // changed at default priority those effects run a task after the commit, behind the hold that
  // render queued (`TextNames`): so the page cuts no set from the commit to the restart, and no
  // read names the route before's set beside the new route's names.
  const restarting = useRef<(() => void) | undefined>(undefined);
  useLayoutEffect(() => {
    const release = page.awaitHold();
    restarting.current = release;
    return release;
  }, [page, pathname]);
  useEffect(() => {
    page.restart();
    restarting.current?.();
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
