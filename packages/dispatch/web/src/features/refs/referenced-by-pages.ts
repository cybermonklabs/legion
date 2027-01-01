import type { ReferencedByCountV2, ReferencedByRowsV2 } from "@legion/contracts/dispatch-api-v2";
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
import { useCallback, useEffect, useMemo, useSyncExternalStore } from "react";

import { api } from "../../api/client";
import { lastReadContext, onRemoveReaderReads } from "../../api/query-client";
import { backgroundRead, promote, readingAs, sameRead } from "../../api/read-purpose";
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
  const same = sameRead();
  const count = referencedByCountQuery(reference, surface);
  const joined = client.getQueryState(count.queryKey)?.fetchStatus !== "idle";
  const read = client.fetchQuery({ ...count, staleTime: 0 });
  const cached = () => client.getQueryCache().find({ exact: true, queryKey: count.queryKey });
  const query = cached();
  const answer = await read.catch(() => undefined);
  if (!joined || (answer?.sent ?? 0) > sent || cached() !== query) return answer;
  return same(() => client.fetchQuery({ ...count, staleTime: 0 })).catch(() => undefined);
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
    meta: { readsBeside: 1 },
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
  const unobserve = new QueryObserver(client, {
    ...count,
    enabled: ({ state }) => state.data === undefined && ownerOf(client, reference, surface).asked(),
  }).subscribe(() => undefined);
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
  readonly count: number | undefined;
}

export interface ReferencedByFailure {
  readonly window: number;
  readonly again: ReferencedByReadAgain | undefined;
}

export interface ReferencedByReadState {
  readonly surface: ReferencedBySurface;
  readonly failed: ReferencedByFailure | undefined;
  readonly end: ReferencedByEnd | undefined;
  readonly refreshFailed: boolean;
}

export type ReferencedByControl = "more" | "retry";

export interface ReferencedByListState extends ReferencedByReadState {
  readonly window: number;
  readonly pressing: ReferencedByControl | undefined;
}

export interface ReferencedByList {
  state(): ReferencedByListState;
  subscribe(changed: () => void): () => void;
  open(): () => void;
  press(): Promise<boolean>;
  retry(): Promise<boolean>;
}

export interface ReferencedByWindow {
  rows: number;
}

export function referencedByWindow(): ReferencedByWindow {
  return { rows: REFERENCED_BY_PAGE_ROWS };
}

export interface ReferencedByRead {
  state(): ReferencedByReadState;
  list(window: ReferencedByWindow): ReferencedByList;
}

export interface ReferencedByView {
  readonly empty: boolean;
  readonly rows: number;
  readonly listed: number | undefined;
  readonly left: number | undefined;
  readonly more: boolean;
  readonly failed: boolean;
  readonly refreshFailed: boolean;
}

function rowKeys(pages: Pages | undefined): string[] {
  return (heldReferencedByRows(pages) ?? []).map(referencedByRowKey);
}

function follows(pages: Pages | undefined): boolean {
  return pages?.pages.at(-1)?.more === true;
}

function heldRows(pages: Pages | undefined): number {
  return heldReferencedByRows(pages)?.length ?? 0;
}

export function stopsShort(pages: Pages | undefined, window: number): boolean {
  return follows(pages) && heldRows(pages) < window;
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
  return count !== undefined && countLifts(end, count.count, count.sent ?? 0);
}

function countLifts(end: ReferencedByEnd, count: number, sent: number): boolean {
  return end.count !== undefined && count !== end.count && sent > end.pages;
}

function endHolds(
  { end, refreshFailed }: ReferencedByReadState,
  pages: Pages | undefined,
  count: ReferencedByCount | undefined
): boolean {
  if (end === undefined || refreshFailed) return false;
  if (pages?.pages[0]?.sent === undefined || follows(pages)) return false;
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
    (rows < heldRows(pages) || !endHolds(state, pages, count))
    ? listed - rows
    : undefined;
}

function mayMissARow(
  { refreshFailed, surface }: ReferencedByReadState,
  pages: Pages | undefined
): boolean {
  return surface === "details" && refreshFailed && pages !== undefined && pages.pages.length > 1;
}

function readsAgain(
  state: ReferencedByReadState,
  pages: Pages | undefined,
  count: ReferencedByCount | undefined,
  window: number
): boolean {
  const held = heldRows(pages);
  return (
    held <= window &&
    !follows(pages) &&
    (leftOf(state, pages, count, held) !== undefined || mayMissARow(state, pages))
  );
}

export function referencedByView(
  state: ReferencedByReadState,
  pages: Pages | undefined,
  count: ReferencedByCount | undefined,
  window: number
): ReferencedByView {
  const held = heldRows(pages);
  const rows = Math.min(window, held);
  const again = readsAgain(state, pages, count, window);
  const failed = state.failed !== undefined;
  const more = !failed && pages !== undefined && (held > window || follows(pages) || again);
  return {
    empty: pages !== undefined && held === 0 && !follows(pages),
    failed,
    left: leftOf(state, pages, count, rows),
    listed: listedCountOf(pages, count),
    more,
    refreshFailed: !failed && state.surface === "header" && state.refreshFailed,
    rows,
  };
}

function discarded(event: QueryCacheNotifyEvent): boolean {
  return (
    event.type === "updated" &&
    event.action.type === "setState" &&
    event.query.state.data === undefined
  );
}

interface Ask {
  readonly window: number;
  again: ReferencedByReadAgain | undefined;
  readonly pressed: boolean;
  readonly resolve: (covered: boolean) => void;
}

export class ReferencedByReads implements ReferencedByRead {
  readonly #client: QueryClient;
  readonly #reference: string;
  readonly #surface: ReferencedBySurface;
  readonly hashes: readonly [pages: string, count: string];
  readonly #lists = new Set<{ readonly drawn: ReferencedByWindow }>();
  readonly #asks = new Set<Ask>();
  readonly #listeners = new Set<() => void>();
  #state: ReferencedByReadState;
  #sends = 0;
  #settled = 0;
  #counted: { readonly pages: number; readonly count: Promise<ReferencedByCount | undefined> } = {
    count: Promise.resolve(undefined),
    pages: 0,
  };
  readonly #counts = new Map<number, number>();
  #awaited = false;
  #reach = 0;
  #running = false;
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

  send(): number {
    this.#sends += 1;
    return this.#sends;
  }

  asked(): boolean {
    return this.#sends > 0;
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

  list(drawn: ReferencedByWindow): ReferencedByList {
    const list = { drawn };
    let pressing: { control: ReferencedByControl; covered: Promise<boolean> } | undefined;
    let seen = this.#state;
    let state: ReferencedByListState = {
      ...seen,
      pressing: undefined,
      window: drawn.rows,
    };
    const changed = () => {
      for (const listener of this.#listeners) listener();
    };
    const out = (
      control: ReferencedByControl,
      reach: number,
      ask: (resolve: (covered: boolean) => void) => void
    ) => {
      const { promise, resolve } = Promise.withResolvers<boolean>();
      pressing = { control, covered: promise };
      changed();
      ask((covered) => {
        pressing = undefined;
        if (covered) drawn.rows = Math.max(drawn.rows, reach);
        changed();
        resolve(covered);
      });
      return promise;
    };
    return {
      open: () => {
        this.#lists.add(list);
        const { failed, refreshFailed } = this.#state;
        const ask: Ask = {
          again: undefined,
          pressed: false,
          resolve: () => undefined,
          window: Math.max(drawn.rows, failed?.window ?? 0),
        };
        if (failed !== undefined || refreshFailed) this.#asks.add(ask);
        void this.#run();
        return () => {
          this.#lists.delete(list);
          this.#asks.delete(ask);
          void this.#run();
        };
      },
      press: () =>
        pressing?.covered ??
        out("more", drawn.rows + REFERENCED_BY_PAGE_ROWS, (resolve) =>
          this.#press(drawn.rows, resolve)
        ),
      retry: () => {
        const { failed } = this.#state;
        if (failed !== undefined) {
          return (
            pressing?.covered ?? out("retry", failed.window, (resolve) => this.#retry(resolve))
          );
        }
        const { promise, resolve } = Promise.withResolvers<boolean>();
        this.#retry(resolve);
        return promise;
      },
      state: () => {
        const control = pressing?.control;
        if (seen !== this.#state || state.window !== drawn.rows || state.pressing !== control) {
          seen = this.#state;
          state = { ...seen, pressing: control, window: drawn.rows };
        }
        return state;
      },
      subscribe: (listener) => {
        this.#listeners.add(listener);
        return () => {
          this.#listeners.delete(listener);
        };
      },
    };
  }

  #press(window: number, resolve: (covered: boolean) => void): void {
    const pages = this.#held();
    const count = this.#answered();
    const again = readsAgain(this.#state, pages, count, window)
      ? { count: listedCountOf(pages, count), rows: heldRows(pages) }
      : undefined;
    const reach = window + REFERENCED_BY_PAGE_ROWS;
    if (pages !== undefined && again === undefined && !stopsShort(pages, reach)) resolve(true);
    else {
      this.#asks.add({ again, pressed: true, resolve, window: reach });
      const query = this.#client.getQueryCache().get(this.hashes[0]);
      if (query !== undefined && query.state.fetchStatus !== "idle")
        promote(lastReadContext(query));
    }
    void this.#run();
  }

  #retry(resolve: (covered: boolean) => void): void {
    const { failed, refreshFailed } = this.#state;
    if (failed === undefined && !refreshFailed && this.#held() !== undefined) {
      resolve(true);
      return;
    }
    this.#asks.add({
      again: failed?.again,
      pressed: true,
      resolve,
      window: failed?.window ?? this.#target(),
    });
    void this.#run();
  }

  heard(event: QueryCacheNotifyEvent): void {
    if (event.query.queryHash !== this.hashes[0]) {
      if (event.type === "updated" && event.action.type === "success") {
        const count = this.#answered();
        if (count !== undefined) this.#counts.set(count.count, count.sent ?? 0);
        this.#lift();
      }
      return;
    }
    if (event.type === "removed" || discarded(event)) {
      this.#release();
      this.#set({ refreshFailed: false });
      return;
    }
    if (event.type !== "updated") return;
    const { action, query } = event;
    if (query.state.fetchStatus === "idle") this.#release();
    else this.#hold();
    const next = query.state.fetchMeta?.fetchMore !== undefined;
    if (action.type === "fetch") {
      const held = this.#held();
      this.#reach = this.#target();
      this.#awaited =
        held === undefined ? this.#reach > this.#drawn() : stopsShort(held, this.#reach);
    }
    if (action.type === "error") {
      this.#settled += 1;
      if (query.state.data === undefined) {
        if (this.#awaited) this.#fail();
        return;
      }
      if (next) {
        this.#fail();
        query.setState({ ...query.state, isInvalidated: false });
      } else {
        this.#set({ refreshFailed: true });
        if (this.#awaited) this.#fail();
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
    if (this.#lists.size === 0) return;
    const automatic = lastReadContext(query)?.purpose === "background";
    queueMicrotask(() => void this.#run(automatic));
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

  #drawn(): number {
    let window = 0;
    for (const list of this.#lists) window = Math.max(window, list.drawn.rows);
    return window;
  }

  #target(): number {
    let window = this.#drawn();
    for (const ask of this.#asks) window = Math.max(window, ask.window);
    return window;
  }

  #fail(): void {
    if (this.#state.failed !== undefined) return;
    const again = [...this.#asks].find((ask) => ask.again !== undefined)?.again;
    this.#set({ failed: { again, window: Math.max(this.#reach, this.#target()) } });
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

  async #run(automatic = false): Promise<void> {
    if (this.#running) return;
    this.#running = true;
    try {
      for (let read = this.#next(); read !== undefined; read = this.#next()) {
        if ((await this.#readAs(automatic, read)) === "failed") {
          this.#settle(false);
          return;
        }
      }
    } finally {
      this.#running = false;
    }
  }

  #readAs(automatic: boolean, read: "next" | "all"): Promise<"answered" | "cancelled" | "failed"> {
    if (!automatic || this.#asks.size > 0) return this.#read(read);
    return readingAs(backgroundRead(), () => this.#read(read));
  }

  #next(): "next" | "all" | undefined {
    if (this.#lists.size === 0) this.#settle(false);
    const pages = this.#held();
    if (pages === undefined) return this.#asks.size > 0 ? "all" : undefined;
    const { failed, refreshFailed } = this.#state;
    if (refreshFailed) return this.#asks.size > 0 ? "all" : undefined;
    for (const ask of this.#asks) {
      if (ask.again !== undefined) return "all";
      if (stopsShort(pages, ask.window)) continue;
      this.#asks.delete(ask);
      ask.resolve(true);
    }
    if (failed !== undefined && this.#asks.size === 0) return undefined;
    return stopsShort(pages, this.#target()) ? "next" : undefined;
  }

  async #read(read: "next" | "all"): Promise<"answered" | "cancelled" | "failed"> {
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
      if (before !== undefined && asks.some((ask) => ask.pressed)) this.#fail();
      return "failed";
    }
    if (answer.data?.pages[0]?.sent === before?.pages[0]?.sent) {
      return answer.data === before ? "failed" : "answered";
    }
    const again = asks.find((ask) => ask.again !== undefined)?.again;
    for (const ask of asks) ask.again = undefined;
    if (again !== undefined) this.#end(again);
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
      const formed = { ...end, count: answer?.count ?? again.count };
      const lifted =
        formed.count === undefined ||
        [...this.#counts].some(([count, sent]) => countLifts(formed, count, sent));
      this.#set({ end: lifted ? undefined : formed });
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

const ownersByQuery = new WeakMap<QueryClient, Map<string, ReferencedByReads>>();

onRemoveReaderReads((client) => ownersByQuery.get(client)?.clear());

function ownerOf(
  client: QueryClient,
  reference: string,
  surface: ReferencedBySurface
): ReferencedByReads {
  let byQuery = ownersByQuery.get(client);
  if (byQuery === undefined) {
    const made = new Map<string, ReferencedByReads>();
    client.getQueryCache().subscribe((event) => {
      const owner = made.get(event.query.queryHash);
      owner?.heard(event);
      if (event.type === "removed" && owner?.unused() === true) {
        for (const hash of owner.hashes) made.delete(hash);
      }
    });
    ownersByQuery.set(client, made);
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

export function useReferencedByList(
  reference: string,
  surface: ReferencedBySurface,
  window?: ReferencedByWindow
): { readonly list: ReferencedByList; readonly state: ReferencedByListState } {
  const read = referencedByRead(useQueryClient(), reference, surface);
  const list = useMemo(() => read.list(window ?? referencedByWindow()), [read, window]);
  useEffect(() => list.open(), [list]);
  return { list, state: useSyncExternalStore(list.subscribe, list.state) };
}
