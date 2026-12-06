import {
  hashKey,
  type Query,
  type QueryClient,
  type QueryStatus,
  queryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useMemo, useSyncExternalStore } from "react";

import { api, isAgentListRefilling } from "../../api/client";
import type { Agent } from "../../api/types";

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

interface RegistryLookup {
  readonly byId: ReadonlyMap<string, Agent>;
  readonly titles: ReadonlyMap<string, string>;
}

export const EMPTY_AGENTS: readonly Agent[] = [];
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

/** A listed session's title as the registry gives it: trimmed, and undefined where blank, which
 *  names nobody. */
function nonBlankTitle(title: string | undefined): string | undefined {
  const trimmed = title?.trim();
  return trimmed === undefined || trimmed === "" ? undefined : trimmed;
}

/** The title the registry response `agents` gives `sessionId`, trimmed: undefined for a session
 *  it does not list or lists with a blank title, which names nobody. */
export function registeredTitle(
  agents: readonly Agent[] | undefined,
  sessionId: string
): string | undefined {
  return nonBlankTitle(registeredAgent(agents, sessionId)?.title);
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
  const listed = client.getQueryCache().get(AGENT_LIST_HASH);
  if (listed?.state.status === "error" && listed.state.error !== null) {
    failures.set(listed, listed.state.error);
  }
  client.getQueryCache().subscribe((event) => {
    if (event.type !== "updated") return;
    const { action, query } = event;
    if (action.type !== "error" && action.type !== "success") return;
    if (query.queryHash !== AGENT_LIST_HASH) return;
    if (action.type === "error") failures.set(query, action.error);
    else failures.delete(query);
  });
}

/** Why `client`'s agent list query last failed, while no read of it has succeeded since. */
function keptFailure(client: QueryClient): Error | undefined {
  const query = client.getQueryCache().get(AGENT_LIST_HASH);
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

/**
 * Reads the registry. `enabled` fetches it (a first load only: it never refetches on mount, the
 * shell's poller refreshes it) and registers with the poller; disabled, it still reads whatever
 * the cache holds, so its titles name agents but its states stay `unknown` until a read lands.
 * A read that failed is not asked again by a reader that mounts after it either: a page draws an
 * agent's name in many places, and each of them would ask a failed registry again with every
 * try the dashboard's retry rule allows, where the poller's own interval already asks it again
 * every 15 s.
 */
export function useAgentRegistry(enabled: boolean): AgentRegistry {
  useRegistryPolling(enabled);
  const { data, error, errorUpdateCount, status } = useQuery({
    ...agentsQuery(),
    enabled,
    refetchOnMount: false,
    retryOnMount: false,
  });
  const agents = data ?? EMPTY_AGENTS;
  const lookup = registryLookup(agents);
  // What the registry last answered, rather than what a read of it is doing now
  // (`useAgentListSettled`): a view that read a list gone back to pending as "no answer yet" would
  // drop what the last answer settled - the counts a refused list does not decide, and the page's
  // word that it could not check which claims have lapsed - and draw them again when the poll
  // lands on the same error. A failed refetch keeps the last response's data, so the state goes
  // back to unknown while the cached titles go on naming agents.
  const {
    current: known,
    isError,
    refilling,
  } = useAgentListSettled({ error, errorUpdateCount, status });
  return useMemo(
    () => ({
      isError,
      known,
      lastSeen: (sessionId: string) => lookup.byId.get(sessionId)?.last_seen,
      refilling,
      // A listed row's own `state` decides: the listener judged it from the session's last
      // registration, which is the one thing a list's membership cannot say, since the list
      // carries the unresponsive sessions beside the live ones.
      state: (sessionId: string): AgentState => {
        if (!known) return "unknown";
        const agent = lookup.byId.get(sessionId);
        if (agent === undefined) return "not-running";
        return agent.state === "unresponsive" ? "unresponsive" : "running";
      },
      title: (sessionId: string) => registeredTitle(agents, sessionId),
      titles: lookup.titles,
    }),
    [agents, isError, known, lookup, refilling]
  );
}

/** What a reader that names agents takes of the registry: its titles alone, so that it does not
 *  draw again for what a heartbeat changes (`useRegistryTitles`). */
export type RegistryTitles = Pick<AgentRegistry, "title" | "titles">;

/** Each listed session's id and title, in the response's order: a plain array, which TanStack's
 *  structural sharing keeps the previous reference of while the ids and titles are the same. */
type TitlePairs = readonly (readonly [sessionId: string, title: string])[];

const NO_TITLE_PAIRS: TitlePairs = [];
const titleLookups = new WeakMap<TitlePairs, RegistryTitles>();

function selectTitlePairs(agents: Agent[]): TitlePairs {
  return agents.map((agent) => [agent.session_id, agent.title] as const);
}

/** The titles lookup for one selected array, built once and shared by every reader of it. */
function registryTitles(pairs: TitlePairs): RegistryTitles {
  let lookup = titleLookups.get(pairs);
  if (lookup === undefined) {
    const titles: ReadonlyMap<string, string> = new Map(pairs);
    lookup = { title: (sessionId) => nonBlankTitle(titles.get(sessionId)), titles };
    titleLookups.set(pairs, lookup);
  }
  return lookup;
}

/**
 * The registry's titles, for a reader that names agents and draws no state or `lastSeen`: what
 * `useAgentRegistry(false)` gives for `title` and `titles`, read the same way (the cache's data,
 * never fetched or registered with the poller), but the object it returns changes only with a
 * listed session's id or title, not with the heartbeats (`last_seen`, `state`) that change the
 * data of every poll. It reads `data` alone, so nothing else of the query draws a reader again.
 */
export function useRegistryTitles(): RegistryTitles {
  const { data } = useQuery({
    ...agentsQuery(),
    enabled: false,
    refetchOnMount: false,
    retryOnMount: false,
    select: selectTitlePairs,
  });
  return registryTitles(data ?? NO_TITLE_PAIRS);
}
