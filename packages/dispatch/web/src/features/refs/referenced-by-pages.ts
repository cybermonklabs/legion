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

/** The control that opens a surface's list: it keeps the count observed and, with a count already answered, reads it once again; the cached one names its number until that read answers. */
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

/** The pair of answers a press's read again read, when its pages said that no row follows. */
export interface ReferencedByEnd {
  /** `sent` of the first page of those pages. */
  readonly pages: number;
  /** The keys of their rows, in order. */
  readonly rows: readonly string[];
  /** The count read with them; undefined until it answers. */
  readonly count: { readonly sent: number; readonly count: number | undefined } | undefined;
}

export interface ReferencedByFailure {
  /** A next page; every held page, read by a press (also one that joined a refresh); a press's read again. */
  readonly read: "next" | "all" | "again";
  /** The rows the failed read went up to: Retry reads up to them, and the list then draws them. */
  readonly window: number;
}

export interface ReferencedByReadState {
  readonly surface: ReferencedBySurface;
  /** The rows the owner reads up to: the widest open list's window or pending press. */
  readonly window: number;
  readonly reading: boolean;
  /** Kept until a page read answers, whatever the count does. */
  readonly failed: ReferencedByFailure | undefined;
  readonly end: ReferencedByEnd | undefined;
  /** A refresh's read of the held pages failed, or an open's read of them after one: they stay drawn, and the next open or press reads them again. */
  readonly refreshFailed: boolean;
}

export interface ReferencedByList {
  show(window: number): void;
  close(): void;
}

export interface ReferencedByRead {
  state(): ReferencedByReadState;
  subscribe(changed: () => void): () => void;
  /** A list drawn with `window` rows; it reads up to them, and once a failed read again. */
  open(window: number): ReferencedByList;
  /** Show more pressed on a list of `window` rows: true once the pages cover the next page's rows or the read again ends them, false when a read fails. */
  press(window: number): Promise<boolean>;
  /** The failed read again, up to its window. */
  retry(): Promise<boolean>;
}

export interface ReferencedByView {
  readonly rows: number;
  /** The count the margin names. */
  readonly listed: number | undefined;
  /** Show more's number. */
  readonly left: number | undefined;
  /** Show more stands. */
  readonly more: boolean;
  /** A press of Show more sends a read. */
  readonly reads: boolean;
  /** "Referenced by unavailable." and Retry stand in Show more's place. */
  readonly failed: boolean;
  /** "Referenced by unavailable." and the list's own Retry stand above the held rows. */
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

function endHolds(
  end: ReferencedByEnd | undefined,
  pages: Pages | undefined,
  count: ReferencedByCount | undefined
): boolean {
  const sent = pages?.pages[0]?.sent;
  if (end === undefined || sent === undefined || follows(pages)) return false;
  if (sent > end.pages) {
    const rows = rowKeys(pages);
    if (rows.length !== end.rows.length || rows.some((key, index) => key !== end.rows[index])) {
      return false;
    }
  }
  if (end.count === undefined || (count?.sent ?? 0) <= end.count.sent) return true;
  return count?.count === end.count.count;
}

function readsAgain(
  state: ReferencedByReadState,
  pages: Pages | undefined,
  count: ReferencedByCount | undefined,
  window: number
): boolean {
  if (state.surface !== "details" || pages === undefined || follows(pages)) return false;
  const held = heldReferencedByRows(pages)?.length ?? 0;
  const listed = listedCountOf(pages, count);
  return (
    held <= window && listed !== undefined && listed > held && !endHolds(state.end, pages, count)
  );
}

export function referencedByView(
  state: ReferencedByReadState,
  pages: Pages | undefined,
  count: ReferencedByCount | undefined,
  window: number
): ReferencedByView {
  const held = heldReferencedByRows(pages)?.length ?? 0;
  const rows = Math.min(window, held);
  const listed = listedCountOf(pages, count);
  const left =
    state.surface === "details" &&
    pages !== undefined &&
    listed !== undefined &&
    listed > rows &&
    !endHolds(state.end, pages, count)
      ? listed - rows
      : undefined;
  const again = readsAgain(state, pages, count, window);
  const failed = state.failed !== undefined;
  const more = !failed && pages !== undefined && (held > window || follows(pages) || again);
  return {
    failed,
    left,
    listed,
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
  readonly retry: boolean;
  readonly pressed: boolean;
  readonly resolve: (covered: boolean) => void;
}

class ReferencedByReads implements ReferencedByRead {
  readonly #client: QueryClient;
  readonly #reference: string;
  readonly #surface: ReferencedBySurface;
  readonly #lists = new Set<{ window: number }>();
  readonly #asks = new Set<Ask>();
  readonly #listeners = new Set<() => void>();
  #state: ReferencedByReadState;
  #sends = 0;
  #counted: { readonly pages: number; readonly count: Promise<ReferencedByCount | undefined> } = {
    count: Promise.resolve(undefined),
    pages: 0,
  };
  #running = false;
  #unhold: (() => void) | undefined;

  constructor(client: QueryClient, reference: string, surface: ReferencedBySurface) {
    this.#client = client;
    this.#reference = reference;
    this.#surface = surface;
    this.#state = {
      end: undefined,
      failed: undefined,
      reading: false,
      refreshFailed: false,
      surface,
      window: 0,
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

  open(window: number): ReferencedByList {
    const list = { window };
    this.#lists.add(list);
    const failed = this.#state.failed;
    if (failed !== undefined) {
      this.#asks.add({
        pressed: false,
        read: failed.read === "next" ? undefined : "all",
        resolve: () => undefined,
        retry: true,
        window,
      });
    } else if (this.#state.refreshFailed) {
      this.#asks.add({
        pressed: false,
        read: "all",
        resolve: () => undefined,
        retry: false,
        window,
      });
    }
    this.#changed();
    return {
      close: () => {
        this.#lists.delete(list);
        this.#changed();
      },
      show: (next) => {
        list.window = next;
        this.#changed();
      },
    };
  }

  press(window: number): Promise<boolean> {
    const again = readsAgain(this.#state, this.#held(), this.#answered(), window);
    const { promise, resolve } = Promise.withResolvers<boolean>();
    this.#asks.add({
      pressed: true,
      read: again ? "again" : this.#state.refreshFailed ? "all" : undefined,
      resolve,
      retry: false,
      window: window + REFERENCED_BY_PAGE_ROWS,
    });
    this.#changed();
    return promise;
  }

  retry(): Promise<boolean> {
    const failed = this.#state.failed;
    if (failed === undefined) return Promise.resolve(true);
    const { promise, resolve } = Promise.withResolvers<boolean>();
    this.#asks.add({
      pressed: true,
      read: failed.read === "next" ? undefined : failed.read,
      resolve,
      retry: true,
      window: failed.window,
    });
    this.#changed();
    return promise;
  }

  heard(event: QueryCacheNotifyEvent): void {
    if (event.type === "removed") {
      this.#release();
      return;
    }
    if (event.type !== "updated") return;
    const { action, query } = event;
    if (query.state.fetchStatus === "idle") this.#release();
    else this.#hold();
    const next = query.state.fetchMeta?.fetchMore !== undefined;
    if (action.type === "error" && query.state.data !== undefined) {
      if (next) this.#set({ failed: { read: "next", window: this.#target() } });
      else this.#set({ refreshFailed: true });
      return;
    }
    if (action.type !== "success" || action.manual === true) return;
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

  #target(): number {
    let window = 0;
    for (const list of this.#lists) window = Math.max(window, list.window);
    for (const ask of this.#asks) window = Math.max(window, ask.window);
    return window;
  }

  #changed(): void {
    this.#set({ window: this.#target() });
    void this.#run();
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
    this.#set({ window: this.#target() });
  }

  async #run(): Promise<void> {
    if (this.#running) return;
    this.#running = true;
    try {
      for (let read = this.#next(); read !== undefined; read = this.#next()) {
        this.#set({ reading: true });
        if (!(await this.#read(read))) {
          this.#settle(false);
          return;
        }
      }
    } finally {
      this.#running = false;
      this.#set({ reading: false });
    }
  }

  #next(): Read | undefined {
    const pages = this.#held();
    if (pages === undefined) {
      this.#settle(true);
      return undefined;
    }
    for (const ask of this.#asks) {
      if (ask.read === undefined && !stopsShort(pages, ask.window)) {
        this.#asks.delete(ask);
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
    if ((this.#lists.size > 0 || asks.length > 0) && stopsShort(pages, this.#target())) {
      return "next";
    }
    this.#set({ window: this.#target() });
    return undefined;
  }

  async #read(read: Read): Promise<boolean> {
    const before = this.#held();
    const observer = new InfiniteQueryObserver(this.#client, this.#pagesQuery());
    const answer =
      read === "next"
        ? await observer.fetchNextPage({ cancelRefetch: false })
        : await observer.refetch({ cancelRefetch: false });
    if (answer.isError) {
      const pressed = [...this.#asks].some((ask) => ask.pressed);
      if (pressed && this.#state.failed === undefined) {
        this.#set({ failed: { read: read === "next" ? "all" : read, window: this.#target() } });
      }
      return false;
    }
    if (read === "next") return answer.data !== before;
    for (const ask of this.#asks) ask.read = undefined;
    if (read === "again") this.#end();
    return true;
  }

  #end(): void {
    const pages = this.#held();
    const sent = pages?.pages[0]?.sent;
    if (sent === undefined || follows(pages)) return;
    this.#set({ end: { count: undefined, pages: sent, rows: rowKeys(pages) } });
    const counted = this.#counted;
    void (counted.pages === sent ? counted.count : Promise.resolve(undefined)).then((answer) => {
      const end = this.#state.end;
      if (end?.pages !== sent || end.count !== undefined) return;
      const count = answer ?? this.#answered();
      this.#set({ end: { ...end, count: { count: count?.count, sent: count?.sent ?? 0 } } });
    });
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
    client.getQueryCache().subscribe((event) => made.get(event.query.queryHash)?.heard(event));
    owners.set(client, made);
    byQuery = made;
  }
  const hash = hashKey(referencedByPagesQuery(reference, surface).queryKey);
  let owner = byQuery.get(hash);
  if (owner === undefined) {
    owner = new ReferencedByReads(client, reference, surface);
    byQuery.set(hash, owner);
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
