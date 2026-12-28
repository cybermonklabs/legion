import type { ReferencedByCountV2, ReferencedByRowsV2 } from "@legion/contracts";
import {
  hashKey,
  type InfiniteData,
  InfiniteQueryObserver,
  infiniteQueryOptions,
  type QueryCacheNotifyEvent,
  type QueryClient,
  QueryObserver,
  queryOptions,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useSyncExternalStore } from "react";

import { api } from "../../api/client";
import { referencedByRowKey } from "./referenced-by-keys";
import { drawnKinds } from "./referenced-by-kinds";

export type ReferencedBySurface = "details" | "header";

export type ReferencedByPage = ReferencedByRowsV2 & { readonly sent?: number };

export type ReferencedByCount = ReferencedByCountV2 & { readonly sent?: number };

type Pages = InfiniteData<ReferencedByPage>;

export const REFERENCED_BY_PAGE_ROWS = 20;

function listedBy(reference: string, surface: ReferencedBySurface) {
  const { edgeKinds, nodeKinds } = drawnKinds();
  return { kind: edgeKinds, node_kind: nodeKinds, surface, to: reference };
}

export const referencedByCountQuery = (reference: string, surface: ReferencedBySurface) =>
  queryOptions({
    queryFn: async ({ client }): Promise<ReferencedByCount> => {
      const sent = ownerOf(client, reference, surface).send();
      return { ...(await api.getReferencedByCount(listedBy(reference, surface))), sent };
    },
    queryKey: ["referenced-by-count", reference, surface] as const,
  });

async function readCountAfter(
  client: QueryClient,
  reference: string,
  surface: ReferencedBySurface,
  sent: number
): Promise<ReferencedByCount | undefined> {
  const count = referencedByCountQuery(reference, surface);
  const joined = client.getQueryState(count.queryKey)?.fetchStatus !== "idle";
  const answer = await client.fetchQuery({ ...count, staleTime: 0 }).catch(() => undefined);
  if (!joined || (answer?.sent ?? 0) > sent) return answer;
  return client.fetchQuery({ ...count, staleTime: 0 }).catch(() => undefined);
}

export const referencedByPagesQuery = (reference: string, surface: ReferencedBySurface) =>
  infiniteQueryOptions({
    getNextPageParam: (last: ReferencedByPage) =>
      last.more ? last.offset + last.limit : undefined,
    initialPageParam: 0,
    queryFn: async ({ client, pageParam, signal }): Promise<ReferencedByPage> => {
      const request = {
        ...listedBy(reference, surface),
        limit: REFERENCED_BY_PAGE_ROWS,
        offset: pageParam,
      };
      if (pageParam !== 0) return api.getReferencedByPage(request, { signal });
      const owner = ownerOf(client, reference, surface);
      const sent = owner.send();
      const page = api.getReferencedByPage(request, { signal });
      owner.countAfter(sent, readCountAfter(client, reference, surface, sent));
      return { ...(await page), sent };
    },
    queryKey: ["referenced-by", reference, surface] as const,
  });

function listedCountOf(
  pages: Pages | undefined,
  count: ReferencedByCount | undefined
): number | undefined {
  const first = pages?.pages[0];
  if (first?.sent === undefined) return count?.count;
  return (count?.sent ?? 0) > first.sent ? count?.count : undefined;
}

function listedCount(
  client: QueryClient,
  reference: string,
  surface: ReferencedBySurface
): number | undefined {
  return listedCountOf(
    client.getQueryData(referencedByPagesQuery(reference, surface).queryKey),
    client.getQueryData(referencedByCountQuery(reference, surface).queryKey)
  );
}

function useListedCount(reference: string, surface: ReferencedBySurface): number | undefined {
  const client = useQueryClient();
  const subscribe = useCallback(
    (changed: () => void) => {
      const reads = new Set([
        hashKey(referencedByCountQuery(reference, surface).queryKey),
        hashKey(referencedByPagesQuery(reference, surface).queryKey),
      ]);
      return client.getQueryCache().subscribe((event) => {
        if (reads.has(event.query.queryHash)) changed();
      });
    },
    [client, reference, surface]
  );
  return useSyncExternalStore(subscribe, () => listedCount(client, reference, surface));
}

export function mountReferencedByMargin(
  client: QueryClient,
  reference: string,
  surface: ReferencedBySurface
): () => void {
  const count = referencedByCountQuery(reference, surface);
  const unobserve = new QueryObserver(client, { ...count, enabled: false }).subscribe(
    () => undefined
  );
  if (client.getQueryData(count.queryKey) !== undefined) {
    void client.fetchQuery({ ...count, staleTime: 0 }).catch(() => undefined);
  }
  return unobserve;
}

export function useReferencedByMargin(
  reference: string,
  surface: ReferencedBySurface
): number | undefined {
  const client = useQueryClient();
  useEffect(
    () => mountReferencedByMargin(client, reference, surface),
    [client, reference, surface]
  );
  return useListedCount(reference, surface);
}

type HeldEdge = NonNullable<ReferencedByPage["items"]>[number];

export function heldReferencedByRows(pages: Pages | undefined): HeldEdge[] | undefined {
  if (pages === undefined) return undefined;
  const seen = new Set<string>();
  return pages.pages.flatMap((page) =>
    (page.items ?? []).filter((edge) => {
      const key = referencedByRowKey(edge);
      if (seen.has(key)) return false;
      seen.add(key);
      return true;
    })
  );
}

export interface SourceSize {
  readonly nodes: number;
  readonly rows: number;
}

export function heldReferencedBySources(pages: Pages | undefined): ReadonlyMap<string, SourceSize> {
  const sizes = new Map<string, SourceSize>();
  for (const page of pages?.pages ?? []) {
    for (const source of page.sources ?? []) {
      if (!sizes.has(source.key)) sizes.set(source.key, source);
    }
  }
  return sizes;
}

export interface ReferencedByReadAgain {
  readonly rows: number;
  readonly count: number | undefined;
}

export interface ReferencedByEnd {
  readonly pages: number;
  readonly rows: readonly string[];
  readonly count:
    | { readonly count: number | undefined; readonly sent: number | undefined }
    | undefined;
}

export interface ReferencedByFailure {
  readonly read: "next" | "all" | "again";
  readonly window: number;
  readonly again: ReferencedByReadAgain | undefined;
}

export interface ReferencedByReadState {
  readonly surface: ReferencedBySurface;
  readonly failed: ReferencedByFailure | undefined;
  readonly end: ReferencedByEnd | undefined;
  readonly refreshFailed: boolean;
}

export interface ReferencedByList {
  show(window: number): void;
  close(): void;
}

export interface ReferencedByRead {
  state(): ReferencedByReadState;
  subscribe(changed: () => void): () => void;
  open(window: number): ReferencedByList;
  press(window: number): Promise<boolean>;
  retry(): Promise<boolean>;
}

export interface ReferencedByView {
  readonly rows: number;
  readonly listed: number | undefined;
  readonly left: number | undefined;
  readonly more: boolean;
  readonly reads: boolean;
  readonly failed: boolean;
  readonly refreshFailed: boolean;
}

function rowKeys(pages: Pages | undefined): string[] {
  return (heldReferencedByRows(pages) ?? []).map(referencedByRowKey);
}

function follows(pages: Pages | undefined): boolean {
  return pages?.pages.at(-1)?.more === true;
}

function stopsShort(pages: Pages | undefined, window: number): boolean {
  const last = pages?.pages.at(-1);
  return last?.more === true && last.offset + last.limit < window;
}

function lifts(
  end: ReferencedByEnd,
  pages: Pages | undefined,
  count: ReferencedByCount | undefined
): boolean {
  const first = pages?.pages[0]?.sent;
  if (first !== undefined && first > end.pages) {
    if (follows(pages)) return true;
    const rows = rowKeys(pages);
    if (rows.length !== end.rows.length || rows.some((key, index) => key !== end.rows[index])) {
      return true;
    }
  }
  const pair = end.count;
  return (
    pair !== undefined &&
    count?.sent !== undefined &&
    count.sent > end.pages &&
    count.sent !== pair.sent &&
    count.count !== pair.count
  );
}

function endHolds(
  end: ReferencedByEnd | undefined,
  pages: Pages | undefined,
  count: ReferencedByCount | undefined
): boolean {
  if (end === undefined || pages?.pages[0]?.sent === undefined || follows(pages)) return false;
  return !lifts(end, pages, count);
}

function leftOf(
  state: ReferencedByReadState,
  pages: Pages | undefined,
  count: ReferencedByCount | undefined,
  rows: number
): number | undefined {
  const listed = listedCountOf(pages, count);
  return state.surface === "details" &&
    pages !== undefined &&
    listed !== undefined &&
    listed > rows &&
    !endHolds(state.end, pages, count)
    ? listed - rows
    : undefined;
}

function readsAgain(
  state: ReferencedByReadState,
  pages: Pages | undefined,
  count: ReferencedByCount | undefined,
  window: number
): boolean {
  const held = heldReferencedByRows(pages)?.length ?? 0;
  return held <= window && !follows(pages) && leftOf(state, pages, count, held) !== undefined;
}

export function referencedByView(
  state: ReferencedByReadState,
  pages: Pages | undefined,
  count: ReferencedByCount | undefined,
  window: number
): ReferencedByView {
  const held = heldReferencedByRows(pages)?.length ?? 0;
  const rows = Math.min(window, held);
  const again = readsAgain(state, pages, count, window);
  const failed = state.failed !== undefined;
  const more = !failed && pages !== undefined && (held > window || follows(pages) || again);
  return {
    failed,
    left: leftOf(state, pages, count, rows),
    listed: listedCountOf(pages, count),
    more,
    reads:
      stopsShort(pages, window + REFERENCED_BY_PAGE_ROWS) || again || (more && state.refreshFailed),
    refreshFailed: !failed && state.surface === "header" && state.refreshFailed,
    rows,
  };
}

type Read = ReferencedByFailure["read"];

interface Ask {
  readonly window: number;
  read: "all" | "again" | undefined;
  readonly again: ReferencedByReadAgain | undefined;
  readonly retry: boolean;
  readonly pressed: boolean;
  readonly resolve: (covered: boolean) => void;
}

class ReferencedByReads implements ReferencedByRead {
  readonly #client: QueryClient;
  readonly #reference: string;
  readonly #surface: ReferencedBySurface;
  readonly hashes: readonly [pages: string, count: string];
  readonly #lists = new Set<{ window: number }>();
  readonly #asks = new Set<Ask>();
  readonly #listeners = new Set<() => void>();
  #state: ReferencedByReadState;
  #sends = 0;
  #settled = 0;
  #counted: { readonly pages: number; readonly count: Promise<ReferencedByCount | undefined> } = {
    count: Promise.resolve(undefined),
    pages: 0,
  };
  #running = false;
  #granted = 0;
  #unhold: (() => void) | undefined;

  constructor(client: QueryClient, reference: string, surface: ReferencedBySurface) {
    this.#client = client;
    this.#reference = reference;
    this.#surface = surface;
    this.hashes = [
      hashKey(referencedByPagesQuery(reference, surface).queryKey),
      hashKey(referencedByCountQuery(reference, surface).queryKey),
    ];
    this.#state = {
      end: undefined,
      failed: undefined,
      refreshFailed: false,
      surface,
    };
  }

  readonly state = (): ReferencedByReadState => this.#state;

  readonly subscribe = (changed: () => void): (() => void) => {
    this.#listeners.add(changed);
    return () => {
      this.#listeners.delete(changed);
    };
  };

  send(): number {
    this.#sends += 1;
    return this.#sends;
  }

  countAfter(pages: number, count: Promise<ReferencedByCount | undefined>): void {
    this.#counted = { count, pages };
  }

  unused(): boolean {
    const cache = this.#client.getQueryCache();
    return (
      this.#lists.size === 0 &&
      this.#asks.size === 0 &&
      this.hashes.every((hash) => cache.get(hash) === undefined)
    );
  }

  open(window: number): ReferencedByList {
    const list = { window };
    this.#lists.add(list);
    this.#granted = 0;
    const { failed, refreshFailed } = this.#state;
    if (failed !== undefined) {
      this.#asks.add({
        again: undefined,
        pressed: false,
        read: failed.read === "next" ? undefined : "all",
        resolve: () => undefined,
        retry: true,
        window: Math.max(window, failed.window),
      });
    } else if (refreshFailed) {
      this.#asks.add({
        again: undefined,
        pressed: false,
        read: "all",
        resolve: () => undefined,
        retry: false,
        window,
      });
    }
    void this.#run();
    return {
      close: () => {
        this.#lists.delete(list);
        this.#granted = 0;
        void this.#run();
      },
      show: (next) => {
        if (next > list.window && next > this.#granted && this.#walking()) {
          this.#asks.add({
            again: undefined,
            pressed: true,
            read: "all",
            resolve: () => undefined,
            retry: false,
            window: next,
          });
        }
        if (next <= this.#granted) this.#granted = 0;
        list.window = next;
        void this.#run();
      },
    };
  }

  press(window: number): Promise<boolean> {
    const pages = this.#held();
    const count = this.#answered();
    const again = readsAgain(this.#state, pages, count, window);
    const { refreshFailed } = this.#state;
    const { promise, resolve } = Promise.withResolvers<boolean>();
    this.#asks.add({
      again: again
        ? {
            count: listedCountOf(pages, count),
            rows: Math.min(window, heldReferencedByRows(pages)?.length ?? 0),
          }
        : undefined,
      pressed: true,
      read: again ? "again" : refreshFailed ? "all" : undefined,
      resolve,
      retry: false,
      window: window + REFERENCED_BY_PAGE_ROWS,
    });
    void this.#run();
    return promise;
  }

  retry(): Promise<boolean> {
    const { failed, refreshFailed } = this.#state;
    if (failed === undefined && !refreshFailed && this.#held() !== undefined) {
      return Promise.resolve(true);
    }
    const { promise, resolve } = Promise.withResolvers<boolean>();
    this.#asks.add(
      failed === undefined
        ? {
            again: undefined,
            pressed: false,
            read: "all",
            resolve,
            retry: false,
            window: this.#target(),
          }
        : {
            again: failed.again,
            pressed: true,
            read: failed.read === "next" ? undefined : failed.read,
            resolve,
            retry: true,
            window: failed.window,
          }
    );
    void this.#run();
    return promise;
  }

  heard(event: QueryCacheNotifyEvent): void {
    if (event.query.queryHash !== this.hashes[0]) {
      if (event.type === "updated" && event.action.type === "success") this.#lift();
      return;
    }
    if (event.type === "removed") {
      this.#release();
      return;
    }
    if (event.type !== "updated") return;
    const { action, query } = event;
    if (query.state.fetchStatus === "idle") this.#release();
    else this.#hold();
    const next = query.state.fetchMeta?.fetchMore !== undefined;
    if (action.type === "error") {
      this.#settled += 1;
      if (query.state.data === undefined) return;
      if (next) {
        this.#set({ failed: { again: undefined, read: "next", window: this.#target() } });
        query.setState({ ...query.state, isInvalidated: false });
      } else {
        this.#set({ refreshFailed: true });
      }
      return;
    }
    if (action.type !== "success") return;
    this.#lift();
    if (action.manual === true) return;
    this.#settled += 1;
    if (this.#state.failed !== undefined) this.#set({ failed: undefined });
    if (next) return;
    this.#set({ refreshFailed: false });
    if (this.#lists.size > 0) queueMicrotask(() => void this.#run());
  }

  #pagesQuery() {
    return referencedByPagesQuery(this.#reference, this.#surface);
  }

  #held(): Pages | undefined {
    return this.#client.getQueryData(this.#pagesQuery().queryKey);
  }

  #answered(): ReferencedByCount | undefined {
    return this.#client.getQueryData(
      referencedByCountQuery(this.#reference, this.#surface).queryKey
    );
  }

  #walking(): boolean {
    const state = this.#client.getQueryState(this.#pagesQuery().queryKey);
    return (
      state !== undefined &&
      state.fetchStatus !== "idle" &&
      state.fetchMeta?.fetchMore === undefined &&
      state.data !== undefined
    );
  }

  #target(): number {
    let window = 0;
    for (const list of this.#lists) window = Math.max(window, list.window);
    for (const ask of this.#asks) window = Math.max(window, ask.window);
    return window;
  }

  #set(patch: Partial<ReferencedByReadState>): void {
    const keys = Object.keys(patch) as (keyof ReferencedByReadState)[];
    if (keys.every((key) => this.#state[key] === patch[key])) return;
    this.#state = { ...this.#state, ...patch };
    for (const changed of this.#listeners) changed();
  }

  #settle(covered: boolean): void {
    const asks = [...this.#asks];
    this.#asks.clear();
    for (const ask of asks) ask.resolve(covered);
  }

  async #run(): Promise<void> {
    if (this.#running) return;
    this.#running = true;
    try {
      let followed = false;
      for (let read = this.#next(); read !== undefined; read = this.#next()) {
        const outcome = await this.#read(read, followed);
        if (outcome === "failed") {
          this.#settle(false);
          return;
        }
        followed = outcome === "cancelled" && (followed || read === "next");
      }
    } finally {
      this.#running = false;
    }
  }

  #next(): Read | undefined {
    if (this.#lists.size === 0) this.#settle(false);
    const pages = this.#held();
    if (pages === undefined) return this.#asks.size > 0 ? "all" : undefined;
    for (const ask of this.#asks) {
      if (ask.read === undefined && !stopsShort(pages, ask.window)) {
        this.#asks.delete(ask);
        if (ask.pressed) this.#granted = Math.max(this.#granted, ask.window);
        ask.resolve(true);
      }
    }
    const asks = [...this.#asks];
    if (this.#state.failed !== undefined && !asks.some((ask) => ask.retry)) {
      this.#settle(false);
      return undefined;
    }
    const all = asks.find((ask) => ask.read === "again") ?? asks.find((ask) => ask.read === "all");
    if (all?.read !== undefined) return all.read;
    return this.#lists.size > 0 && stopsShort(pages, this.#target()) ? "next" : undefined;
  }

  async #read(read: Read, followed: boolean): Promise<"answered" | "cancelled" | "failed"> {
    const settled = this.#settled;
    const before = this.#held();
    const observer = new InfiniteQueryObserver(this.#client, this.#pagesQuery());
    const answer =
      read === "next"
        ? await observer.fetchNextPage({ cancelRefetch: false })
        : await observer.refetch({ cancelRefetch: false });
    if (this.#settled === settled) return "cancelled";
    const asks = [...this.#asks];
    if (answer.isError) {
      if ((followed || asks.some((ask) => ask.pressed)) && this.#state.failed === undefined) {
        this.#set({
          failed: {
            again: asks.find((ask) => ask.again !== undefined)?.again,
            read: read === "next" ? "all" : read,
            window: this.#target(),
          },
        });
      }
      return "failed";
    }
    if (read === "next") return answer.data === before ? "failed" : "answered";
    const again = asks.find((ask) => ask.read === "again")?.again;
    for (const ask of asks) ask.read = undefined;
    if (read === "again" && again !== undefined) this.#end(again);
    return "answered";
  }

  #end(again: ReferencedByReadAgain): void {
    const pages = this.#held();
    const first = pages?.pages[0]?.sent;
    if (pages === undefined || first === undefined || follows(pages)) return;
    const rows = rowKeys(pages);
    if (this.#state.failed !== undefined || rows.length > again.rows) return;
    this.#set({ end: { count: undefined, pages: first, rows } });
    const counted = this.#counted;
    void (counted.pages === first ? counted.count : Promise.resolve(undefined)).then((answer) => {
      const end = this.#state.end;
      if (end?.pages !== first || end.count !== undefined) return;
      this.#set({
        end: { ...end, count: { count: answer?.count ?? again.count, sent: answer?.sent } },
      });
      this.#lift();
    });
  }

  #lift(): void {
    const end = this.#state.end;
    if (end !== undefined && lifts(end, this.#held(), this.#answered())) {
      this.#set({ end: undefined });
    }
  }

  #hold(): void {
    if (this.#unhold !== undefined) return;
    this.#unhold = new InfiniteQueryObserver(this.#client, {
      ...this.#pagesQuery(),
      enabled: false,
    }).subscribe(() => undefined);
  }

  #release(): void {
    const unhold = this.#unhold;
    this.#unhold = undefined;
    unhold?.();
  }
}

const owners = new WeakMap<QueryClient, Map<string, ReferencedByReads>>();

function ownerOf(
  client: QueryClient,
  reference: string,
  surface: ReferencedBySurface
): ReferencedByReads {
  let byQuery = owners.get(client);
  if (byQuery === undefined) {
    const made = new Map<string, ReferencedByReads>();
    client.getQueryCache().subscribe((event) => {
      const owner = made.get(event.query.queryHash);
      owner?.heard(event);
      if (event.type === "removed" && owner?.unused() === true) {
        for (const hash of owner.hashes) made.delete(hash);
      }
    });
    owners.set(client, made);
    byQuery = made;
  }
  const hash = hashKey(referencedByPagesQuery(reference, surface).queryKey);
  let owner = byQuery.get(hash);
  if (owner === undefined) {
    owner = new ReferencedByReads(client, reference, surface);
    for (const each of owner.hashes) byQuery.set(each, owner);
  }
  return owner;
}

export function referencedByRead(
  client: QueryClient,
  reference: string,
  surface: ReferencedBySurface
): ReferencedByRead {
  return ownerOf(client, reference, surface);
}

export function useReferencedByRead(
  reference: string,
  surface: ReferencedBySurface,
  window: number
): { readonly read: ReferencedByRead; readonly state: ReferencedByReadState } {
  const read = referencedByRead(useQueryClient(), reference, surface);
  const state = useSyncExternalStore(read.subscribe, read.state);
  const list = useRef<ReferencedByList | undefined>(undefined);
  const shown = useRef(window);
  shown.current = window;
  useEffect(() => {
    const opened = read.open(shown.current);
    list.current = opened;
    return () => {
      list.current = undefined;
      opened.close();
    };
  }, [read]);
  useEffect(() => {
    list.current?.show(window);
  }, [window]);
  return { read, state };
}
