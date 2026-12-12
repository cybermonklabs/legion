import { KNOWN_SESSIONS_MAX } from "@legion/contracts";
import {
  hashKey,
  type Query,
  type QueryClient,
  type QueryStatus,
  queryOptions,
  type UseQueryResult,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useContext, useEffect, useMemo, useRef, useSyncExternalStore } from "react";

import { api, isAgentListRefilling } from "../../api/client";
import type { Agent } from "../../api/types";
import { useMarginDrawer } from "../issue-page/margin-slot";
import { REFERENCE_READ, useReferenceQuery } from "./reference-query";
import { ReferenceReadsHeld } from "./reference-reads-held";

/**
 * The agent registry (`GET /api/v1/agents`: the sessions the Envoy listener lists, as of
 * Dispatch's copy of its list, at most 5 s old) as every surface reads it. One query key, one
 * lookup built per response, and one poller: `AgentRegistryPoller`, mounted once in the app
 * shell, refreshes the registry every 15 s while anything registered through `useRegistryPolling`
 * is mounted: each enabled `useAgentRegistry` reader (a session's `AgentName`, a claim chip, the
 * issues table's claim filter, the search palette's send offer), each `useAgents(…, true)`
 * caller, and each reference to a session or a role a surface draws (`useReferenceData` in
 * `reference-target.ts`), so a session renamed or a role taken up while the page is open reads
 * as it is now. A reader never polls on its own: TanStack runs one interval per observer, so N
 * readers mounted at different times would fetch up to N times per 15 s. The poller keeps
 * TanStack's default of not polling a hidden tab.
 */

/** A session's running state, from the registry only. `running`: listed by the latest
 *  successful read, with the listener calling it live. `unresponsive`: listed, but past the
 *  listener's live window and inside its gone horizon - it has missed heartbeats, it has not
 *  ended, and it keeps its roles and claims (dispatch://INFRA-392). `not-running`: the latest
 *  read succeeded and does not list it. `unknown`: no successful read yet, or the latest read
 *  failed. A row from a server that names no state is `running`, which is what membership alone
 *  ever meant. */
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

/** The poller's cadence: `AGENT_REGISTRY_POLL_MS`, or the browser suite's own where it set a
 *  positive one (`window.__dispatchAgentRegistryPollMs`). Read at each render of the poller. */
export function agentRegistryPollMs(): number {
  const set = typeof window === "undefined" ? undefined : window.__dispatchAgentRegistryPollMs;
  return typeof set === "number" && Number.isFinite(set) && set > 0 ? set : AGENT_REGISTRY_POLL_MS;
}

/** The registry query every reader shares. */
export const agentsQuery = () =>
  queryOptions({
    queryKey: ["agents"],
    queryFn: () => api.listAgents(),
    staleTime: 10_000,
  });

/** The registry's rows of the sessions `ids` names and of the sessions holding a role `roles`
 *  names (`GET /api/v1/agents?id=&role=`), which a page that names a few
 *  sessions reads in place of the whole list. Each set is keyed sorted and once, so two readers
 *  naming the same sessions and roles share one read. Beneath the whole list's key, so a refresh of
 *  the list by its prefix reaches it, and never that key, so no reader of the whole list draws
 *  these few rows as all of them. */
export const namedAgentsQuery = (ids: readonly string[], roles: readonly string[]) => {
  const named = { ids: [...new Set(ids)].sort(), roles: [...new Set(roles)].sort() };
  return queryOptions({
    queryKey: ["agents", named],
    queryFn: () => api.listAgents({ id: named.ids, role: named.roles }),
    staleTime: 10_000,
  });
};

/** One read of named sessions and roles (`namedAgentsQuery`): at most `KNOWN_SESSIONS_MAX` names
 *  in all, which is what the route answers in one request. */
interface NamedAgentRead {
  readonly ids: readonly string[];
  readonly roles: readonly string[];
}

/** The sessions and roles the open page has named, in the reads they were batched into. The
 *  names of the readers of one draw go out as one read, and the names a later draw adds as a
 *  read of their own, so no read already answered is asked again under a new key. Module state,
 *  as the poller's cadence is: the shell's one poller refreshes these reads and stands outside
 *  the page that names them. Held while a reader that names sessions is mounted and dropped
 *  when the last of them goes, so the next page names its own (`useNamedAgents`). */
let namedReads: readonly NamedAgentRead[] = [];
let namedIds = new Set<string>();
let namedRoles = new Set<string>();
let namedReaders = 0;
/** The names said since the last flush, which go out as one read: every reader of one draw
 *  says its own in one effect flush, so a page naming many sessions costs one request and not
 *  one for each name, as the known-sessions read batches a page's ids (`known-sessions.ts`). */
let pendingIds: string[] = [];
let pendingRoles: string[] = [];
let flushing = false;
const namedListeners = new Set<() => void>();

function namedSnapshot(): readonly NamedAgentRead[] {
  return namedReads;
}

function subscribeNamed(listener: () => void): () => void {
  namedListeners.add(listener);
  return () => {
    namedListeners.delete(listener);
  };
}

/** Puts the sessions `ids` names and the roles `roles` names among the page's reads: the ones no
 *  read holds yet, in reads of at most `KNOWN_SESSIONS_MAX` names each, after the task that
 *  said them, so the names of one draw are one read. */
function nameAgents(ids: readonly string[], roles: readonly string[]): void {
  for (const id of ids) {
    if (id !== "" && !namedIds.has(id) && !pendingIds.includes(id)) pendingIds.push(id);
  }
  for (const role of roles) {
    if (role !== "" && !namedRoles.has(role) && !pendingRoles.includes(role)) {
      pendingRoles.push(role);
    }
  }
  if (flushing || (pendingIds.length === 0 && pendingRoles.length === 0)) return;
  flushing = true;
  setTimeout(flushNames, 0);
}

/** Makes the reads of the names said since the last flush (`nameAgents`). */
function flushNames(): void {
  flushing = false;
  const addedIds = pendingIds;
  const addedRoles = pendingRoles;
  pendingIds = [];
  pendingRoles = [];
  if (addedIds.length === 0 && addedRoles.length === 0) return;
  for (const id of addedIds) namedIds.add(id);
  for (const role of addedRoles) namedRoles.add(role);
  const reads: NamedAgentRead[] = [];
  const named = addedIds.length + addedRoles.length;
  for (let from = 0; from < named; from += KNOWN_SESSIONS_MAX) {
    const to = Math.min(from + KNOWN_SESSIONS_MAX, named);
    reads.push({
      ids: addedIds.slice(Math.min(from, addedIds.length), Math.min(to, addedIds.length)),
      roles: addedRoles.slice(
        Math.max(0, from - addedIds.length),
        Math.max(0, to - addedIds.length)
      ),
    });
  }
  namedReads = [...namedReads, ...reads];
  for (const listener of namedListeners) listener();
}

/** Keeps the page's named reads while the calling reader is mounted; the last one to go drops
 *  them, so a page that follows names its own sessions from nothing. */
function holdNamedAgents(): () => void {
  namedReaders += 1;
  return () => {
    namedReaders -= 1;
    if (namedReaders > 0) return;
    namedReads = [];
    namedIds = new Set();
    namedRoles = new Set();
    pendingIds = [];
    pendingRoles = [];
    for (const listener of namedListeners) listener();
  };
}

/** The sessions and the roles a reader of the registry names, which the page reads in place of
 *  the whole list. A reader that names none reads the whole list, as
 *  every reader does on `main`. */
export interface AgentNames {
  /** The ids of the sessions whose rows the reader draws. */
  readonly ids?: readonly string[];
  /** The roles whose holders the reader draws. */
  readonly roles?: readonly string[];
}

const NO_NAMES: readonly string[] = [];
const NO_NAMED_READS: readonly NamedAgentRead[] = [];
const NO_ANSWERED: readonly boolean[] = [];
const EMPTY_ASKED: { readonly ids: ReadonlySet<string>; readonly roles: ReadonlySet<string> } = {
  ids: new Set(),
  roles: new Set(),
};
const NO_SUBSCRIPTION = () => () => {};
const noNamedSnapshot = (): readonly NamedAgentRead[] => NO_NAMED_READS;
const noPollingSnapshot = (): boolean => false;

/** What the page's named reads have answered, combined over them all. */
interface NamedAnswers {
  /** Whether each read, in `namedReads`' order, holds a current answer. */
  readonly answered: readonly boolean[];
  readonly isError: boolean;
  readonly failure: Error | undefined;
  readonly rows: readonly Agent[];
}

/** One value for as long as the reads answer the same, so the rows keep one identity and the
 *  lookup built over them is built once (`registryLookup`). */
function combineNamed(
  client: QueryClient,
  hashes: readonly string[],
  results: readonly UseQueryResult<Agent[], Error>[]
): NamedAnswers {
  const answered: boolean[] = [];
  const rows: Agent[] = [];
  let failure: Error | undefined;
  let isError = false;
  results.forEach((result, at) => {
    answered.push(result.isSuccess);
    for (const agent of result.data ?? []) rows.push(agent);
    if (!result.isSuccess && result.errorUpdateCount > 0) {
      isError = true;
      failure ??= result.error ?? keptFailure(client, hashes[at]);
    }
  });
  return { answered, failure, isError, rows };
}

/** Combines only the listed rows across the page's named reads, so a title reader that names no
 *  session keeps one identity while newly batched ended sessions return no live rows. */
function combineNamedRows(results: readonly UseQueryResult<Agent[], Error>[]): NamedAnswers {
  const rows: Agent[] = [];
  for (const result of results) {
    for (const agent of result.data ?? []) rows.push(agent);
  }
  return rows.length === 0
    ? EMPTY_ANSWERS
    : { answered: NO_ANSWERED, failure: undefined, isError: false, rows };
}

/** Shares the page's batched session and role reads.
 *  A reader naming sessions or roles observes only batches containing those names.
 *  A title-only reader combines the listed rows from every batch.
 *  A `held` reader (`ReferenceReadsHeld`) names nothing, since the poller reads a new batch at
 *  once, and follows neither the batches nor their reads: it reads what the cache holds as it
 *  renders. When the hold ends it names its own and subscribes, as a mount does. */
function useNamedAgents(
  names: AgentNames | undefined,
  observe: boolean,
  held: boolean
): {
  readonly answers: NamedAnswers;
  /** The sessions and roles the reads that answered named: a session among them that the rows
   *  do not list is one the registry does not list. */
  readonly asked: { readonly ids: ReadonlySet<string>; readonly roles: ReadonlySet<string> };
} {
  const client = useQueryClient();
  useEffect(() => {
    if (observe) recordFailures(client);
  }, [client, observe]);
  const reads = useSyncExternalStore(
    observe && !held ? subscribeNamed : NO_SUBSCRIPTION,
    observe ? namedSnapshot : noNamedSnapshot,
    observe ? namedSnapshot : noNamedSnapshot
  );
  const ids = names?.ids ?? NO_NAMES;
  const roles = names?.roles ?? NO_NAMES;
  const named = names !== undefined;
  const asking = `${[...ids].sort().join(" ")}\n${[...roles].sort().join(" ")}`;
  useEffect(() => {
    if (!named || held) return;
    const release = holdNamedAgents();
    nameAgents(ids, roles);
    return release;
  }, [asking, held, named]);
  // A reader that names specific sessions or roles observes only the batches holding them, so
  // later batches for other rows on the page neither flip its settled state back to unknown nor
  // re-render it.
  const relevant = useRef<readonly NamedAgentRead[]>(NO_NAMED_READS);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `asking` encodes `ids` and `roles`
  const matched = useMemo(() => {
    if (!observe) return NO_NAMED_READS;
    if (!named) return reads;
    const wantIds = new Set(ids);
    const wantRoles = new Set(roles);
    const next = reads.filter(
      (read) =>
        read.ids.some((id) => wantIds.has(id)) || read.roles.some((role) => wantRoles.has(role))
    );
    const prev = relevant.current;
    if (prev.length === next.length && prev.every((read, at) => read === next[at])) return prev;
    relevant.current = next;
    return next;
  }, [asking, named, observe, reads]);
  const queries = useMemo(
    () =>
      matched.map((read) => ({
        ...namedAgentsQuery(read.ids, read.roles),
        refetchOnMount: false,
        retryOnMount: false,
      })),
    [matched]
  );
  const hashes = useMemo(
    () => (named ? queries.map((query) => hashKey(query.queryKey)) : NO_NAMES),
    [named, queries]
  );
  const combineScoped = useCallback(
    (results: readonly UseQueryResult<Agent[], Error>[]) => combineNamed(client, hashes, results),
    [client, hashes]
  );
  const answers = useQueries({
    queries,
    combine: named ? combineScoped : combineNamedRows,
    subscribed: !held,
  });
  const asked = useMemo(() => {
    if (!named) return EMPTY_ASKED;
    const askedIds = new Set<string>();
    const askedRoles = new Set<string>();
    matched.forEach((read, at) => {
      if (answers.answered[at] !== true) return;
      for (const id of read.ids) askedIds.add(id);
      for (const role of read.roles) askedRoles.add(role);
    });
    return { ids: askedIds, roles: askedRoles };
  }, [answers.answered, matched, named]);
  return { answers, asked };
}

/** The registry rows a surface reads, with what the reads behind them settled: what
 *  `useAgentRegistry` judges a session's state from, and what a reference to a session or a role
 *  reads (`reference-target.ts`). */
export interface RegistryRows {
  readonly agents: readonly Agent[];
  /** The latest of the reads behind `agents` succeeded. */
  readonly current: boolean;
  /** Whether the reads behind `agents` decide `sessionId`: under the whole list every id, once
   *  a read has answered; under the named reads, an id a read that answered named. */
  readonly decides: (sessionId: string) => boolean;
  /** Whether a successful requested scope decides the holders of this particular role. */
  readonly decidesRole: (role: string) => boolean;
  /** A read behind `agents` has answered, so a session it named and `agents` does not list is
   *  one the registry does not list. */
  readonly held: boolean;
  /** The latest read failed and none has succeeded since. */
  readonly isError: boolean;
  /** That failure was Envoy answering that its agent list is refilling. */
  readonly refilling: boolean;
}

/** Named rows override the whole list, regardless of which read answered last. Only a reader
 *  with an explicit answered scope drops whole-list rows omitted from that scope. */
function mergeRegistryRows(
  whole: readonly Agent[],
  named: readonly Agent[],
  asked?: { readonly ids: ReadonlySet<string>; readonly roles: ReadonlySet<string> }
): readonly Agent[] {
  if (named.length === 0 && asked === undefined) return whole;
  if (whole.length === 0) return named;
  const listed = new Set(named.map((agent) => agent.session_id));
  const kept = whole.filter(
    (agent) =>
      !listed.has(agent.session_id) &&
      !(
        asked !== undefined &&
        (asked.ids.has(agent.session_id) ||
          (agent.roles ?? []).some((role) => asked.roles.has(role)))
      )
  );
  return named.length === 0 && kept.length === whole.length ? whole : [...kept, ...named];
}

interface RegistryLookup {
  readonly byId: ReadonlyMap<string, Agent>;
  readonly titles: ReadonlyMap<string, string>;
}

export const EMPTY_AGENTS: readonly Agent[] = [];
const EMPTY_ANSWERS: NamedAnswers = {
  answered: NO_ANSWERED,
  failure: undefined,
  isError: false,
  rows: EMPTY_AGENTS,
};
const lookups = new WeakMap<readonly Agent[], RegistryLookup>();

/** The lookup for one registry response, built once and shared by every reader of it. */
function registryLookup(agents: readonly Agent[]): RegistryLookup {
  let lookup = lookups.get(agents);
  if (lookup === undefined) {
    lookup = {
      byId: new Map(agents.map((agent) => [agent.session_id, agent])),
      titles: new Map(agents.map((agent) => [agent.session_id, agent.title])),
    };
    lookups.set(agents, lookup);
  }
  return lookup;
}

/** The agent the registry response `agents` lists under `sessionId`, through the lookup every
 *  reader of that response shares. */
export function registeredAgent(
  agents: readonly Agent[] | undefined,
  sessionId: string
): Agent | undefined {
  return agents === undefined ? undefined : registryLookup(agents).byId.get(sessionId);
}

/** The title the registry response `agents` gives `sessionId`, trimmed: undefined for a session
 *  it does not list or lists with a blank title, which names nobody. */
export function registeredTitle(
  agents: readonly Agent[] | undefined,
  sessionId: string
): string | undefined {
  const title = registeredAgent(agents, sessionId)?.title.trim();
  return title === undefined || title === "" ? undefined : title;
}

let pollingReaders = 0;
const pollingListeners = new Set<() => void>();

function notifyPollingListeners(): void {
  for (const listener of pollingListeners) {
    listener();
  }
}

function subscribePolling(listener: () => void): () => void {
  pollingListeners.add(listener);
  return () => {
    pollingListeners.delete(listener);
  };
}

function pollingWanted(): boolean {
  return pollingReaders > 0;
}

/** Keeps the shell's `AgentRegistryPoller` refreshing the registry while `active` and mounted. */
export function useRegistryPolling(active: boolean): void {
  useEffect(() => {
    if (!active) {
      return;
    }
    pollingReaders += 1;
    notifyPollingListeners();
    return () => {
      pollingReaders -= 1;
      notifyPollingListeners();
    };
  }, [active]);
}

/** Why each client's agent list query last failed, kept until a read of it succeeds, whatever time
 *  passes: the query clears its own error while a later read is out, and a view that mounts or
 *  draws again in that window must name the same reason as the views around it. Keyed by the query
 *  itself, so the reason goes with the query it explains - when its client drops it, or the client
 *  goes - and a second client, another page's or another case's, reads nothing of this one's. */
const failures = new WeakMap<Query, Error>();

/** What picks the agent list query out of a client's cache. */
const AGENT_LIST_HASH = hashKey(agentsQuery().queryKey);

/** The clients whose cache `recordFailures` already listens to. */
const recordedClients = new WeakSet<QueryClient>();

/** Keeps `failures` for `client` from its query cache itself: each failure of the agent list query
 *  sets its reason and each success removes it, as the query takes them, so the reason kept is the
 *  latest failure's whichever views were mounted when it came. One listener per client, never
 *  removed: the client's cache holds it, so it lives as long as the client. The shell's poller and
 *  each view that reads the reason (`useAgentListSettled`: each registry view and each `useAgents`
 *  caller) install it, so a page or a case without the poller has it too; a failure the query
 *  already holds when the listener is installed is kept as well. */
function recordFailures(client: QueryClient): void {
  if (recordedClients.has(client)) return;
  recordedClients.add(client);
  for (const query of client.getQueryCache().findAll({ queryKey: ["agents"] })) {
    if (query.state.status === "error" && query.state.error !== null) {
      failures.set(query, query.state.error);
    }
  }
  client.getQueryCache().subscribe((event) => {
    if (event.type !== "updated") return;
    const { action, query } = event;
    if (action.type !== "error" && action.type !== "success") return;
    if (query.queryKey[0] !== "agents") return;
    if (action.type === "error") failures.set(query, action.error);
    else failures.delete(query);
  });
}

/** Why `client`'s agent list query last failed, while no read of it has succeeded since. */
function keptFailure(client: QueryClient, hash = AGENT_LIST_HASH): Error | undefined {
  const query = client.getQueryCache().get(hash);
  return query === undefined ? undefined : failures.get(query);
}

/**
 * What the agent list's reads last settled, for a reader of the list whose query holds `error`,
 * `errorUpdateCount` and `status` now, rather than what a read of it is doing now: a read that is
 * out never takes the last answer away. A list that has only ever failed goes back to pending,
 * with no error, while each later read is out, and a view that read that as no answer yet would
 * drop what the failure said and say it again when the read lands on the same error.
 *
 * `current`: the latest read succeeded. `isError`: a failure has been recorded
 * (`errorUpdateCount`) and no read has succeeded since; the count stands through every later
 * read. `failure`: why that failure came - the query's `error`, else, while a later read is out
 * and the query holds none, the reason the reader's client keeps (`recordFailures`) until a read
 * succeeds - so every view of the list names the same reason throughout. `refilling`: that
 * reason is Envoy answering that its agent list is refilling (`isAgentListRefilling`), which a
 * view says in place of an unreachable listener.
 */
export function useAgentListSettled({
  error,
  errorUpdateCount,
  status,
}: {
  readonly error: Error | null;
  readonly errorUpdateCount: number;
  readonly status: QueryStatus;
}): { current: boolean; failure: Error | undefined; isError: boolean; refilling: boolean } {
  const client = useQueryClient();
  useEffect(() => recordFailures(client), [client]);
  const current = status === "success";
  const isError = !current && errorUpdateCount > 0;
  const failure = error ?? keptFailure(client);
  return { current, failure, isError, refilling: isError && isAgentListRefilling(failure) };
}

/** The one owner of the registry's refresh cadence, mounted once in the app shell. */
export function AgentRegistryPoller(): null {
  const wanted = useSyncExternalStore(subscribePolling, pollingWanted, pollingWanted);
  const named = useSyncExternalStore(subscribeNamed, namedSnapshot, namedSnapshot);
  const client = useQueryClient();
  useEffect(() => recordFailures(client), [client]);
  const pollMs = agentRegistryPollMs();
  useQuery({
    ...agentsQuery(),
    enabled: wanted,
    refetchInterval: wanted ? pollMs : false,
    // Coming back on after a pause refetches only data at least one poll old, so a reader that
    // remounts moments after the last one unmounted does not add a request inside the cadence.
    staleTime: pollMs,
  });
  // The named reads of the page that made them are refreshed on the
  // same cadence, so a session renamed or a role taken up while the new issue page is open reads
  // as it is now. They stand for the whole list there, and only a page that names sessions has
  // any, so this poller polls one of the two and never both.
  useQueries({
    queries: named.map((read) => ({
      ...namedAgentsQuery(read.ids, read.roles),
      refetchInterval: pollMs,
      staleTime: pollMs,
    })),
  });
  return null;
}

export interface AgentRegistry {
  /** The session's running state (`AgentState`). */
  state(sessionId: string): AgentState;
  /** The session's current registry title, when listed with a non-blank one. */
  title(sessionId: string): string | undefined;
  /** When the listener last heard the session (epoch ms), when listed. */
  lastSeen(sessionId: string): number | undefined;
  /** Every listed session's registry title, for the contracts naming functions. */
  readonly titles: ReadonlyMap<string, string>;
  /** A read of the registry has answered and the latest one succeeded: until then every state
   *  is `unknown`, so a view judging what the states decide judges nothing yet. */
  readonly known: boolean;
  /** The latest read failed: every state is `unknown`, and a view that would judge an absence
   *  says it could not check instead. */
  readonly isError: boolean;
  /** The failed read's reason was Envoy answering that its agent list is refilling
   *  (`isAgentListRefilling`), which a view says in place of an unreachable listener. */
  readonly refilling: boolean;
}

interface CachedAgentRead {
  readonly data: readonly Agent[] | undefined;
  readonly error: Error | null;
  readonly errorUpdateCount: number;
  readonly failure: Error | undefined;
  readonly status: QueryStatus;
}

interface CachedRegistryStore {
  readonly snapshot: () => RegistryRows;
  readonly wholeSnapshot: () => RegistryRows;
  readonly subscribe: (listener: () => void) => () => void;
}

const cachedRegistries = new WeakMap<QueryClient, CachedRegistryStore>();

/** Title readers share one cache listener and a snapshot for each title source, without query
 * observers: the whole list outside the new issue page, named rows over it inside the page.
 * Fetch progress and unrelated queries leave the snapshots and their lookups unchanged. */
function cachedRegistry(client: QueryClient): CachedRegistryStore {
  const existing = cachedRegistries.get(client);
  if (existing !== undefined) return existing;
  const cache = client.getQueryCache();
  const isList = (query: Query): boolean =>
    query.queryKey[0] === "agents" &&
    (query.queryKey.length === 1 ||
      (query.queryKey.length === 2 &&
        query.queryKey[1] !== null &&
        typeof query.queryKey[1] === "object" &&
        "ids" in query.queryKey[1] &&
        "roles" in query.queryKey[1]));
  const reads = new Map<Query, CachedAgentRead>();
  const listeners = new Set<() => void>();
  let snapshot: RegistryRows;
  let wholeSnapshot: RegistryRows;
  const remember = (query: Query): boolean => {
    const { data, error, errorUpdateCount, status } = query.state;
    const previous = reads.get(query);
    if (
      previous !== undefined &&
      previous.data === data &&
      previous.error === error &&
      previous.errorUpdateCount === errorUpdateCount &&
      previous.status === status
    ) {
      return false;
    }
    reads.set(query, {
      data: data as readonly Agent[] | undefined,
      error,
      errorUpdateCount,
      failure: status === "success" ? undefined : (error ?? previous?.failure),
      status,
    });
    return true;
  };
  const combine = (wholeOnly: boolean, previous: RegistryRows | undefined): RegistryRows => {
    const wholeQuery = cache.get(AGENT_LIST_HASH);
    const whole = wholeQuery === undefined ? undefined : reads.get(wholeQuery);
    let agents = whole?.data ?? EMPTY_AGENTS;
    if (!wholeOnly) {
      const named: Agent[] = [];
      for (const [query, read] of reads) {
        if (query.queryKey.length === 1) continue;
        for (const agent of read.data ?? EMPTY_AGENTS) named.push(agent);
      }
      agents = mergeRegistryRows(agents, named);
    }
    if (
      previous !== undefined &&
      previous.agents !== agents &&
      previous.agents.length === agents.length &&
      previous.agents.every((agent, at) => agent === agents[at])
    ) {
      agents = previous.agents;
    }
    const current = whole?.status === "success";
    const held = whole?.data !== undefined;
    const isError = !current && (whole?.errorUpdateCount ?? 0) > 0;
    const refilling = isError && isAgentListRefilling(whole?.failure);
    if (
      previous !== undefined &&
      previous.agents === agents &&
      previous.current === current &&
      previous.held === held &&
      previous.isError === isError &&
      previous.refilling === refilling
    ) {
      return previous;
    }
    return {
      agents,
      current,
      decides: () => current || held,
      decidesRole: () => current || held,
      held,
      isError,
      refilling,
    };
  };
  for (const query of cache.findAll({ queryKey: ["agents"] })) {
    if (isList(query)) remember(query);
  }
  snapshot = combine(false, undefined);
  wholeSnapshot = combine(true, undefined);
  cache.subscribe((event) => {
    if (!isList(event.query)) return;
    if (event.type === "removed") {
      if (!reads.delete(event.query)) return;
    } else if (event.type === "added" || event.type === "updated") {
      if (!remember(event.query)) return;
    } else {
      return;
    }
    const next = combine(false, snapshot);
    const nextWhole = combine(true, wholeSnapshot);
    if (next === snapshot && nextWhole === wholeSnapshot) return;
    snapshot = next;
    wholeSnapshot = nextWhole;
    for (const listener of listeners) listener();
  });
  const store: CachedRegistryStore = {
    snapshot: () => snapshot,
    wholeSnapshot: () => wholeSnapshot,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  };
  cachedRegistries.set(client, store);
  return store;
}

/** Reads cached titles live without starting a query, a named batch or registry polling.
 * Only the new issue page (`useMarginDrawer`) reads named titles over the whole list; other
 * surfaces read the whole list alone, even after a visit leaves named reads cached.
 * Under a hold (`ReferenceReadsHeld`) the reader takes the shared snapshot as it renders and
 * adds no listener, so a changed answer draws no far-off card again; it follows the snapshot
 * once the hold ends. The store's one cache listener keeps both snapshots current. */
export function useCachedAgentRegistry(): AgentRegistry {
  const store = cachedRegistry(useQueryClient());
  const snapshot = useMarginDrawer() === undefined ? store.wholeSnapshot : store.snapshot;
  const subscribe = useContext(ReferenceReadsHeld) ? NO_SUBSCRIPTION : store.subscribe;
  return useRegistry(useSyncExternalStore(subscribe, snapshot, snapshot));
}

/**
 * Reads the registry: the whole list, as every surface reads it on `main`, or - on the new issue
 * page, for a reader that names the sessions and roles it draws - the rows of those alone.
 * The page is the one the shell hands its Details drawer to
 * (`useMarginDrawer`), as the page's other narrowed reads find it, so every other surface reads
 * the whole list whatever it names. A reader reads the page's named rows whether or not it names
 * any, so a reader that only spells a name out of the registry's titles (`useAgentText`) draws
 * the page's answers.
 *
 * Under a hold (`ReferenceReadsHeld`) every read here keeps its observer unsubscribed, the reader
 * names nothing to the page's batches and keeps the poller off: it reads what the cache holds as
 * it renders. Once the hold ends it names its sessions and subscribes, which asks what a mount
 * asks (`useReferenceQuery`).
 */
export function useRegistryRows(
  enabled: boolean,
  names?: AgentNames,
  /** A drawn reference keeps `REFERENCE_READ` on mount and late enabling: a cached 404 is an
   *  answer, but a transient failure is retried. Ordinary name readers never retry on mount;
   *  the shell's poller refreshes their read. */
  reference = false
): RegistryRows {
  const held = useContext(ReferenceReadsHeld);
  const inDrawer = useMarginDrawer() !== undefined && names !== undefined;
  const wholeActive = useSyncExternalStore(
    inDrawer && !held ? subscribePolling : NO_SUBSCRIPTION,
    inDrawer ? pollingWanted : noPollingSnapshot,
    inDrawer ? pollingWanted : noPollingSnapshot
  );
  const narrowed = inDrawer && !wholeActive;
  const observe = !reference || enabled;
  const { answers, asked } = useNamedAgents(narrowed ? names : undefined, observe, held);
  useRegistryPolling(enabled && !inDrawer && !held);
  const read = useReferenceQuery(
    reference && !enabled
      ? undefined
      : {
          ...agentsQuery(),
          enabled: enabled && !narrowed,
          refetchOnMount: false,
          retryOnMount: reference ? REFERENCE_READ.retryOnMount : false,
        }
  );
  const data = read?.data;
  const whole = data ?? EMPTY_AGENTS;
  const settled = useAgentListSettled({
    error: read?.error ?? null,
    errorUpdateCount: read?.errorUpdateCount ?? 0,
    status: read?.status ?? "pending",
  });
  const named = answers.rows;
  const narrowedAsked = narrowed ? asked : undefined;
  // Every reader on the page takes its named rows over the whole list's (`useAgentText` names
  // sessions from them). A reader that names sessions also drops the whole list's row of each
  // session and role a named read answered: an answer that leaves one out says it is not listed,
  // so a row the cache kept from an earlier whole read no longer names it running.
  const agents = useMemo(
    () => mergeRegistryRows(whole, named, narrowedAsked),
    [named, narrowedAsked, whole]
  );
  const narrowedAnswered =
    narrowed &&
    answers.answered.length > 0 &&
    answers.answered.every(Boolean) &&
    (names?.ids ?? NO_NAMES).every((id) => id === "" || asked.ids.has(id)) &&
    (names?.roles ?? NO_NAMES).every((role) => role === "" || asked.roles.has(role));
  const failure = narrowed ? answers.failure : settled.failure;
  const isError = narrowed ? answers.isError : settled.isError;
  return useMemo(
    () => ({
      agents,
      current: narrowed ? narrowedAnswered : settled.current,
      decides: (sessionId: string) =>
        narrowedAsked !== undefined
          ? narrowedAsked.ids.has(sessionId)
          : settled.current || data !== undefined,
      decidesRole: (role: string) =>
        narrowedAsked !== undefined
          ? narrowedAsked.roles.has(role)
          : settled.current || data !== undefined,
      held: narrowed ? narrowedAnswered : data !== undefined,
      isError,
      refilling: isError && isAgentListRefilling(failure),
    }),
    [agents, data, failure, isError, narrowed, narrowedAnswered, narrowedAsked, settled.current]
  );
}

/**
 * Reads the registry. `enabled` fetches it (a first load only: it never refetches on mount, the
 * shell's poller refreshes it) and registers with the poller; disabled, it still reads whatever
 * the cache holds, so its titles name agents but its states stay `unknown` until a read lands.
 * A read that failed is not asked again by a reader that mounts after it either: a page draws an
 * agent's name in many places, and each of them would ask a failed registry again with every
 * try the dashboard's retry rule allows, where the poller's own interval already asks it again
 * every 15 s.
 *
 * Under a hold (`ReferenceReadsHeld`: a card far off the screen in a long list) the reader stays
 * unsubscribed and keeps the poller off (`useRegistryRows`): it reads the list the cache holds as
 * it renders, and follows the list again once the hold ends. Every byline's `AgentName` of a card
 * reads it, and every `useAgentText` of a card reads the shared snapshot, which holds the same
 * way (`useCachedAgentRegistry`), so on the largest issue's Conversation each answer of the list
 * would draw every name of a thousand cards again, in one task.
 */
export function useAgentRegistry(enabled: boolean, names?: AgentNames): AgentRegistry {
  return useRegistry(useRegistryRows(enabled, names));
}

function useRegistry(rows: RegistryRows): AgentRegistry {
  const agents = rows.agents;
  const lookup = registryLookup(agents);
  // What the registry last answered, rather than what a read of it is doing now
  // (`useAgentListSettled`): a view that read a list gone back to pending as "no answer yet" would
  // drop what the last answer settled - the counts a refused list does not decide, and the page's
  // word that it could not check which claims have lapsed - and draw them again when the poll
  // lands on the same error. A failed refetch keeps the last response's data, so the state goes
  // back to unknown while the cached titles go on naming agents.
  const { current: known, decides, isError, refilling } = rows;
  return useMemo(
    () => ({
      isError,
      known,
      lastSeen: (sessionId: string) => lookup.byId.get(sessionId)?.last_seen,
      refilling,
      // A listed row's own `state` decides: the listener judged it from the session's last
      // registration, which is the one thing a list's membership cannot say, since the list
      // carries the unresponsive sessions beside the live ones. A session no read of this page
      // named is `unknown`: nothing has been asked about it.
      state: (sessionId: string): AgentState => {
        if (!known || !decides(sessionId)) return "unknown";
        const agent = lookup.byId.get(sessionId);
        if (agent === undefined) return "not-running";
        return agent.state === "unresponsive" ? "unresponsive" : "running";
      },
      title: (sessionId: string) => registeredTitle(agents, sessionId),
      titles: lookup.titles,
    }),
    [agents, decides, isError, known, lookup, refilling]
  );
}
