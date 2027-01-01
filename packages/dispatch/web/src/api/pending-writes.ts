import {
  hashKey,
  type Mutation,
  type MutationCache,
  type MutationCacheNotifyEvent,
  type MutationKey,
  type MutationStatus,
  notifyManager,
  type QueryClient,
  replaceEqualDeep,
  useQueryClient,
} from "@tanstack/react-query";
import {
  type RefObject,
  useCallback,
  useInsertionEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

export interface KeyedMutationFilters {
  readonly exact?: boolean;
  readonly mutationKey: MutationKey;
  readonly predicate?: (mutation: Mutation) => boolean;
  readonly status?: MutationStatus;
}

export type PendingMutationFilters = Omit<KeyedMutationFilters, "status">;

type KeyFilters = Pick<KeyedMutationFilters, "exact" | "mutationKey">;

interface Place {
  readonly exact: boolean;
  readonly hash: string;
}

function placeOf({ exact, mutationKey }: KeyFilters): Place {
  return { exact: exact ?? false, hash: hashKey(mutationKey) };
}

interface Bucket {
  readonly under: Set<Mutation>;
  readonly at: Set<Mutation>;
  readonly underReaders: Set<() => void>;
  readonly atReaders: Set<() => void>;
}

interface Indexed {
  key: MutationKey;
  readonly hash: string;
  readonly prefixes: readonly string[];
}

const NONE: ReadonlySet<Mutation> = new Set();

class MutationsByKey {
  readonly #buckets = new Map<string, Bucket>();
  readonly #held = new Map<Mutation, Indexed | null>();

  constructor(cache: MutationCache) {
    for (const mutation of cache.getAll()) this.#index(mutation);
    cache.subscribe((event) => this.#heard(event));
  }

  read({ exact, hash }: Place): ReadonlySet<Mutation> {
    const bucket = this.#buckets.get(hash);
    if (bucket === undefined) return NONE;
    return exact ? bucket.at : bucket.under;
  }

  subscribe({ exact, hash }: Place, reader: () => void): () => void {
    const bucket = this.#bucket(hash);
    const readers = exact ? bucket.atReaders : bucket.underReaders;
    readers.add(reader);
    return () => {
      readers.delete(reader);
      this.#dropIfEmpty(hash, bucket);
    };
  }

  #heard(event: MutationCacheNotifyEvent): void {
    const { mutation } = event;
    if (mutation === undefined) return;
    const held = this.#held.get(mutation);
    if (event.type === "removed") {
      if (held === undefined) return;
      this.#held.delete(mutation);
      if (held !== null) {
        this.#unindex(mutation, held);
        this.#tell(held);
      }
      return;
    }
    if (held === undefined && event.type !== "added") return;
    const key = mutation.options.mutationKey;
    if (held === null && key === undefined) return;
    if (
      held !== undefined &&
      held !== null &&
      key !== undefined &&
      (held.key === key || hashKey(key) === held.hash)
    ) {
      held.key = key;
      this.#tell(held);
      return;
    }
    if (held !== undefined && held !== null) {
      this.#unindex(mutation, held);
      this.#tell(held);
    }
    const now = this.#index(mutation);
    if (now !== null) this.#tell(now);
  }

  #index(mutation: Mutation): Indexed | null {
    const key = mutation.options.mutationKey;
    if (key === undefined) {
      this.#held.set(mutation, null);
      return null;
    }
    const hash = hashKey(key);
    const prefixes = key.map((_, length) => hashKey(key.slice(0, length)));
    prefixes.push(hash);
    const indexed: Indexed = { hash, key, prefixes };
    this.#held.set(mutation, indexed);
    for (const prefix of prefixes) this.#bucket(prefix).under.add(mutation);
    this.#bucket(hash).at.add(mutation);
    return indexed;
  }

  #unindex(mutation: Mutation, indexed: Indexed): void {
    for (const prefix of indexed.prefixes) {
      const bucket = this.#buckets.get(prefix);
      if (bucket === undefined) continue;
      bucket.under.delete(mutation);
      if (prefix === indexed.hash) bucket.at.delete(mutation);
      this.#dropIfEmpty(prefix, bucket);
    }
  }

  #tell(indexed: Indexed): void {
    for (const prefix of indexed.prefixes) {
      const bucket = this.#buckets.get(prefix);
      if (bucket === undefined) continue;
      for (const reader of bucket.underReaders) reader();
      if (prefix === indexed.hash) for (const reader of bucket.atReaders) reader();
    }
  }

  #bucket(keyHash: string): Bucket {
    let bucket = this.#buckets.get(keyHash);
    if (bucket === undefined) {
      bucket = { at: new Set(), atReaders: new Set(), under: new Set(), underReaders: new Set() };
      this.#buckets.set(keyHash, bucket);
    }
    return bucket;
  }

  #dropIfEmpty(keyHash: string, bucket: Bucket): void {
    if (
      bucket.under.size === 0 &&
      bucket.underReaders.size === 0 &&
      bucket.atReaders.size === 0 &&
      this.#buckets.get(keyHash) === bucket
    ) {
      this.#buckets.delete(keyHash);
    }
  }
}

const indexes = new WeakMap<QueryClient, MutationsByKey>();

function mutationsByKeyOf(client: QueryClient): MutationsByKey {
  let index = indexes.get(client);
  if (index === undefined) {
    index = new MutationsByKey(client.getMutationCache());
    indexes.set(client, index);
  }
  return index;
}

export function subscribeToPendingMutations(
  client: QueryClient,
  filters: KeyFilters,
  reader: () => void
): () => void {
  return mutationsByKeyOf(client).subscribe(placeOf(filters), reader);
}

export function subscribeToMutationCache(
  client: QueryClient,
  listener: (event: MutationCacheNotifyEvent) => void
): () => void {
  mutationsByKeyOf(client);
  return client.getMutationCache().subscribe(listener);
}

function selected<T>(
  entries: ReadonlySet<Mutation>,
  { predicate, status }: KeyedMutationFilters,
  select: (mutation: Mutation) => T
): T[] {
  const found: T[] = [];
  for (const mutation of entries) {
    if (status !== undefined && mutation.state.status !== status) continue;
    if (predicate !== undefined && !predicate(mutation)) continue;
    found.push(select(mutation));
  }
  return found;
}

function anyPendingIn(
  entries: ReadonlySet<Mutation>,
  predicate: PendingMutationFilters["predicate"]
): boolean {
  for (const mutation of entries) {
    if (mutation.state.status === "pending" && (predicate === undefined || predicate(mutation))) {
      return true;
    }
  }
  return false;
}

export function findMutations(client: QueryClient, filters: KeyedMutationFilters): Mutation[] {
  const entries = mutationsByKeyOf(client).read(placeOf(filters));
  return selected(entries, filters, (mutation) => mutation);
}

export function anyPendingMutation(client: QueryClient, filters: PendingMutationFilters): boolean {
  const entries = mutationsByKeyOf(client).read(placeOf(filters));
  return anyPendingIn(entries, filters.predicate);
}

type Read<T> = (entries: ReadonlySet<Mutation>) => T;

interface Reading<T> {
  readonly index: MutationsByKey;
  readonly place: Place;
  readonly snapshot: () => T;
  readonly subscribe: (onStoreChange: () => void, latest: RefObject<Read<T>>) => () => void;
}

function keyedReading<T>(index: MutationsByKey, place: Place, read: Read<T>): Reading<T> {
  let value = read(index.read(place));
  return {
    index,
    place,
    snapshot: () => value,
    subscribe: (onStoreChange, latest) => {
      const refresh = () => {
        const next = replaceEqualDeep(value, latest.current(index.read(place)));
        if (next === value) return;
        value = next;
        notifyManager.schedule(onStoreChange);
      };
      const unsubscribe = index.subscribe(place, refresh);
      refresh();
      return unsubscribe;
    },
  };
}

function useKeyedRead<T>(filters: KeyFilters, read: Read<T>): T {
  const index = mutationsByKeyOf(useQueryClient());
  const place = placeOf(filters);
  const [kept, keep] = useState(() => keyedReading(index, place, read));
  const reading =
    kept.index === index && kept.place.hash === place.hash && kept.place.exact === place.exact
      ? kept
      : keyedReading(index, place, read);
  if (reading !== kept) keep(reading);
  const latestRead = useRef(read);
  useInsertionEffect(() => {
    latestRead.current = read;
  });
  const subscribe = useCallback(
    (onStoreChange: () => void) => reading.subscribe(onStoreChange, latestRead),
    [reading]
  );
  return useSyncExternalStore(subscribe, reading.snapshot, reading.snapshot);
}

export function useKeyedMutationState<TResult>({
  filters,
  select,
}: {
  readonly filters: KeyedMutationFilters;
  readonly select: (mutation: Mutation) => TResult;
}): TResult[] {
  return useKeyedRead(filters, (entries) => selected(entries, filters, select));
}

export function useAnyPendingMutation(filters: PendingMutationFilters): boolean {
  return useKeyedRead(filters, (entries) => anyPendingIn(entries, filters.predicate));
}
