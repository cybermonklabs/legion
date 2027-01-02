import type { Agent } from "@legion/contracts";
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
  createElement,
  type ReactElement,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { useLocation } from "react-router-dom";
import { useThreadsHere } from "../conversation-tree/tree-here";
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
import { buildIssuePath, parseIssuePath } from "./page-routes";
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
export { readAgentStates } from "./agent-registry-store";

export const AGENT_REGISTRY_POLL_MS = 15_000;

declare global {
  interface Window {
    __dispatchAgentRegistryPollMs?: number;
  }
}

function agentRegistryPollMs(): number {
  const set = typeof window === "undefined" ? undefined : window.__dispatchAgentRegistryPollMs;
  return typeof set === "number" && Number.isFinite(set) && set > 0 ? set : AGENT_REGISTRY_POLL_MS;
}

function useNamedValues(names: RegistryNames): readonly string[] {
  const values = namesValues(names);
  const [kept, keep] = useState(values);
  if (sameValues(kept, values)) return kept;
  keep(values);
  return values;
}

const NO_VALUES: readonly string[] = [];

function followNothing(): () => void {
  return () => {};
}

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

function useStatesReads(
  page: RegistryPage,
  values: readonly string[],
  enabled: boolean,
  held: boolean
): void {
  const client = useQueryClient();
  useEffect(() => {
    if (held) return;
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

export const DraftNaming = createContext<string | undefined>(undefined);

export const CachedNaming = createContext(false);

export interface Naming {
  readonly keep?: boolean;
}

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

function sourceTitles(
  titles: ReadonlyMap<string, string>
): Pick<AgentRegistry, "title" | "titles"> {
  return { title: (sessionId: string) => titleIn(titles, sessionId), titles };
}

export function registryTitlesNow(client: QueryClient): Pick<AgentRegistry, "title" | "titles"> {
  const { ledger, page } = registryOf(client);
  const listed = page.full.any()
    ? client.getQueryData<readonly Agent[]>(agentsQuery().queryKey)
    : undefined;
  return sourceTitles(listed === undefined ? ledger.titles() : registryLookup(listed).titles);
}

interface SourcedNames {
  readonly draft: string | undefined;
  readonly names: TextNames;
  readonly page: RegistryPage;
  readonly sources: readonly unknown[];
}

function sourcedNames(
  page: RegistryPage,
  draft: string | undefined,
  sources: readonly unknown[]
): SourcedNames {
  return { draft, names: new TextNames(page, draft === undefined), page, sources };
}

function madeFor(
  made: SourcedNames,
  page: RegistryPage,
  draft: string | undefined,
  sources: readonly unknown[]
): boolean {
  return (
    made.page === page &&
    made.draft === draft &&
    made.sources.length === sources.length &&
    made.sources.every((source, index) => Object.is(source, sources[index]))
  );
}

export function useAgentTitles(...sources: readonly [unknown, ...unknown[]]): {
  readonly name: (sessionId: string) => void;
  readonly registry: Pick<AgentRegistry, "title" | "titles">;
} {
  const client = useQueryClient();
  const { page } = registryOf(client);
  const held = useContext(ReferenceReadsHeld);
  const draft = useContext(DraftNaming);
  const [made, remake] = useState(() => sourcedNames(page, draft, sources));
  const current = madeFor(made, page, draft, sources) ? made : sourcedNames(page, draft, sources);
  if (current !== made) remake(current);
  const { names } = current;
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

function namingPage(pathname: string, inThreads: boolean): string {
  const route = inThreads ? parseIssuePath(pathname) : undefined;
  return route?.kind === "threads" ? buildIssuePath({ key: route.key, kind: "threads" }) : pathname;
}

function PageVisit({ page }: { readonly page: RegistryPage }): null {
  const restarting = useRef<(() => void) | undefined>(undefined);
  useLayoutEffect(() => {
    const release = page.awaitHold();
    restarting.current = release;
    return release;
  }, [page]);
  useEffect(() => {
    page.restart();
    restarting.current?.();
  }, [page]);
  return null;
}

export function AgentRegistryPoller(): ReactElement {
  const client = useQueryClient();
  const { page } = registryOf(client);
  const { pathname, search } = useLocation();
  const here = useThreadsHere(pathname, search);
  const naming = namingPage(pathname, here.threads || here.undecided);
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
  return createElement(PageVisit, { key: naming, page });
}
