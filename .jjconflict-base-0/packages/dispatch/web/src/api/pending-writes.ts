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
import { useInsertionEffect, useRef, useSyncExternalStore } from "react";

/**
 * Which of a client's mutations a reader of pending writes reads: each whose key begins with
 * `mutationKey`, or with `exact` each whose key is `mutationKey`; of those, each in `status` and
 * each `predicate` keeps. These are TanStack's `MutationFilters` with the key required, since a
 * reader reads only the mutations of its own key (`mutationsByKeyOf`). A key begins with another
 * where its first elements hash as that key's do (`hashKey`), which is TanStack's prefix match
 * (`partialMatchKey`) for a key of strings, as each key read here is.
 */
export interface KeyedMutationFilters {
  readonly exact?: boolean;
  readonly mutationKey: MutationKey;
  readonly predicate?: (mutation: Mutation) => boolean;
  readonly status?: MutationStatus;
}

/** The filters of a reader that asks only whether any of its mutations is pending: the status
 *  is `pending` (`KeyedMutationFilters`). */
export type PendingMutationFilters = Omit<KeyedMutationFilters, "status">;

/** The part of a reader's filters that says whose mutations it reads (`KeyedMutationFilters`):
 *  the index finds them by it alone (`placeOf`). */
type KeyFilters = Pick<KeyedMutationFilters, "exact" | "mutationKey">;

/** Where the index holds the mutations a reader reads (`placeOf`): under the key whose hash is
 *  `hash`, or with `exact` at that key alone. */
interface Place {
  readonly exact: boolean;
  readonly hash: string;
}

/** Where the index holds the mutations `filters` name: the one place a reader's key is hashed
 *  (`hashKey`) and its `exact` read. */
function placeOf({ exact, mutationKey }: KeyFilters): Place {
  return { exact: exact ?? false, hash: hashKey(mutationKey) };
}

/** One key of the index (`MutationsByKey`): the mutations under it, and their readers. */
interface Bucket {
  /** Each mutation whose key begins with this key, a mutation of this key itself included, in
   *  the order the cache made them. */
  readonly under: Set<Mutation>;
  /** Each mutation whose key is this key, in the order the cache made them. */
  readonly at: Set<Mutation>;
  /** The readers of `under`, each told of every change of a mutation in it. */
  readonly underReaders: Set<() => void>;
  /** The readers of `at`, each told of every change of a mutation in it. */
  readonly atReaders: Set<() => void>;
}

/** Where the index holds one mutation: the key it holds it by, as the mutation's options last
 *  named it, and that key's hash and the hash of each of its prefixes. */
interface Indexed {
  key: MutationKey;
  /** The hash of `key`. */
  readonly hash: string;
  /** The hash of each prefix of `key`, from the empty key to `key` itself. */
  readonly prefixes: readonly string[];
}

const NONE: ReadonlySet<Mutation> = new Set();

/**
 * The mutations of one client's cache by key, which every reader of pending writes reads them
 * through. Each mutation with a key sits under the hash of each prefix of its key, from the empty
 * key to the whole key, so a reader of a key reads only the mutations under it, and a reader of
 * the exact key only the mutations of that key, never a longer key's. The index takes the cache's
 * mutations as it is made, and hears every change of the cache after that, keeping each key's
 * mutations in the order the cache made them. A change about a mutation tells only the readers of
 * the keys it sits under, so the work one change makes grows with the readers of that mutation's
 * keys and the mutations those keys hold. A reader that searches the whole cache on every change
 * (`useMutationState`, `MutationCache.findAll`) makes work that grows with every reader times
 * every mutation.
 */
class MutationsByKey {
  readonly #buckets = new Map<string, Bucket>();
  /** Each mutation the cache holds, with where the index holds it; `null` for one with no key,
   *  which sits under no key, as no reader of a key reads it. */
  readonly #held = new Map<Mutation, Indexed | null>();

  constructor(cache: MutationCache) {
    for (const mutation of cache.getAll()) this.#index(mutation);
    cache.subscribe((event) => this.#heard(event));
  }

  /** The mutations held at `place` (`placeOf`), in the order the cache made them: the one way a
   *  reader of pending writes reads them. */
  read({ exact, hash }: Place): ReadonlySet<Mutation> {
    const bucket = this.#buckets.get(hash);
    if (bucket === undefined) return NONE;
    return exact ? bucket.at : bucket.under;
  }

  /** Tells `reader` of every change of a mutation that `read(place)` gives, after the index has
   *  taken the change: each that comes into the cache or leaves it, and each change of its state
   *  or of its observers. */
  subscribe({ exact, hash }: Place, reader: () => void): () => void {
    const bucket = this.#bucket(hash);
    const readers = exact ? bucket.atReaders : bucket.underReaders;
    readers.add(reader);
    return () => {
      readers.delete(reader);
      this.#dropIfEmpty(hash, bucket);
    };
  }

  /** Takes one change of the cache, and tells the readers of each key its mutation sits under,
   *  or sat under before the change. A mutation keeps the key it was made with, but for one an
   *  observer's options give a key while it is pending, or take its key from
   *  (`MutationObserver.setOptions`): the cache tells of those options before the mutation takes
   *  them, so the index moves that one to its new key at its next change, after the mutations
   *  already there. */
  #heard(event: MutationCacheNotifyEvent): void {
    const { mutation } = event;
    // An observer's change of options names no mutation while the observer has made none.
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
    // A mutation the cache let go of while it ran still tells the cache of each change, where
    // the cache's own search (`findAll`) no longer finds it: no reader reads it either.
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

  /** Holds `mutation`, under each prefix of its key, last of each key's mutations. */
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

  /** Takes `mutation` out from under each prefix of the key `indexed` holds it by. */
  #unindex(mutation: Mutation, indexed: Indexed): void {
    for (const prefix of indexed.prefixes) {
      const bucket = this.#buckets.get(prefix);
      if (bucket === undefined) continue;
      bucket.under.delete(mutation);
      if (prefix === indexed.hash) bucket.at.delete(mutation);
      this.#dropIfEmpty(prefix, bucket);
    }
  }

  /** Tells the readers of each key that a mutation held where `indexed` says sits under. */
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

  /** Lets go of the key whose hash is `keyHash` once it holds no mutation and has no reader. */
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

/** The index of `client`'s mutation cache by key: one per client, made as it is first read, as
 *  the holds through reads are (`boundHoldsOf`), and kept while the client lives, hearing every
 *  change of its cache. A reader reads it through the functions below, and a listener of the
 *  cache that reads pending writes as it hears a change subscribes through
 *  `subscribeToMutationCache`. */
export function mutationsByKeyOf(client: QueryClient): MutationsByKey {
  let index = indexes.get(client);
  if (index === undefined) {
    index = new MutationsByKey(client.getMutationCache());
    indexes.set(client, index);
  }
  return index;
}

/** Tells `reader` of every change of a mutation of `client` that `filters` name, after the index
 *  has taken the change: each that comes into the cache or leaves it, and each change of its
 *  state or of its observers. */
export function subscribeToPendingMutations(
  client: QueryClient,
  filters: KeyFilters,
  reader: () => void
): () => void {
  return mutationsByKeyOf(client).subscribe(placeOf(filters), reader);
}

/** Tells `listener` of every change of `client`'s mutation cache from now on, each after the
 *  index of the cache by key has taken it: the index is made first, so it hears each change
 *  before `listener` does, and a read of pending writes inside `listener` reads them as the
 *  change left them. */
export function subscribeToMutationCache(
  client: QueryClient,
  listener: (event: MutationCacheNotifyEvent) => void
): () => void {
  mutationsByKeyOf(client);
  return client.getMutationCache().subscribe(listener);
}

/** What `select` makes of each mutation of `entries` in `status` that `predicate` keeps, in their
 *  order: the filters past the key, as TanStack's `matchMutation` reads them. */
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

/** Whether any mutation of `entries` is pending and kept by `predicate`. */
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

/** The mutations of `client` that `filters` keep, in the order the cache made them, read now: what
 *  `getMutationCache().findAll(filters)` answers, read through the index. */
export function findMutations(client: QueryClient, filters: KeyedMutationFilters): Mutation[] {
  const entries = mutationsByKeyOf(client).read(placeOf(filters));
  return selected(entries, filters, (mutation) => mutation);
}

/** Whether any mutation of `client` that `filters` keep is pending now: what
 *  `isMutating(filters) > 0` answers, read through the index. */
export function anyPendingMutation(client: QueryClient, filters: PendingMutationFilters): boolean {
  const entries = mutationsByKeyOf(client).read(placeOf(filters));
  return anyPendingIn(entries, filters.predicate);
}

/** What a reader of one key's mutations keeps for that key (`useKeyedRead`): what `read` makes of
 *  them, kept by a subscription of the reading's own. A reader drawn for another key makes a
 *  reading of that key, so no render changes what another key's subscription reads. */
interface Reading<T> {
  readonly index: MutationsByKey;
  /** Where `index` holds the key's mutations. */
  readonly place: Place;
  /** What the newest committed render makes of the key's mutations. */
  read: (entries: ReadonlySet<Mutation>) => T;
  /** What `read` made of the key's mutations last, as `useSyncExternalStore` reads it. */
  readonly snapshot: () => T;
  /** Hears the key's mutations from now on, as `useSyncExternalStore` subscribes, and makes
   *  `snapshot` again as one of them changes. */
  readonly subscribe: (onStoreChange: () => void) => () => void;
}

/** The reading of the mutations `index` holds at `place`, as `read` makes them now. */
function keyedReading<T>(
  index: MutationsByKey,
  place: Place,
  read: (entries: ReadonlySet<Mutation>) => T
): Reading<T> {
  // What `read` made last, sharing each part that did not change with what it made before
  // (`replaceEqualDeep`).
  let value = read(index.read(place));
  const reading: Reading<T> = {
    index,
    place,
    read,
    snapshot: () => value,
    subscribe: (onStoreChange) => {
      const refresh = () => {
        const next = replaceEqualDeep(value, reading.read(index.read(place)));
        if (next === value) return;
        value = next;
        notifyManager.schedule(onStoreChange);
      };
      const unsubscribe = index.subscribe(place, refresh);
      // A change between the render that read the key and this subscription told no one.
      refresh();
      return unsubscribe;
    },
  };
  return reading;
}

/**
 * What `read` makes of the mutations `filters` name (`placeOf`), as `useMutationState` gives it:
 * made again only as one of those mutations changes, sharing each part that did not change with
 * what it made before, and drawn again through TanStack's `notifyManager` where it changed. It is
 * read as the hook is first drawn and as the key changes. A change of `read` alone shows from the
 * next change of one of those mutations, where `useMutationState` takes changed options at the
 * next change of any mutation in the cache.
 *
 * A render drawn for another key makes a reading of its own, and the reading of the last
 * committed render, with its subscription, goes on as it was until React commits the new one. A
 * render React throws away, such as a transition's that suspends, then leaves the committed
 * reader hearing and showing its own key, as `useMutationState` does, which takes its options
 * only from a committed render.
 */
function useKeyedRead<T>(filters: KeyFilters, read: (entries: ReadonlySet<Mutation>) => T): T {
  const index = mutationsByKeyOf(useQueryClient());
  const place = placeOf(filters);
  const ref = useRef<Reading<T> | null>(null);
  const committed = ref.current;
  const reading =
    committed !== null &&
    committed.index === index &&
    committed.place.hash === place.hash &&
    committed.place.exact === place.exact
      ? committed
      : keyedReading(index, place, read);
  // The render's reading and `read` become the reader's as React commits the render, before every
  // layout effect of that commit: a render React throws away changes neither.
  useInsertionEffect(() => {
    ref.current = reading;
    reading.read = read;
  });
  return useSyncExternalStore(reading.subscribe, reading.snapshot, reading.snapshot);
}

/** What `select` makes of each mutation that `filters` keep, in the order the cache made them:
 *  what `useMutationState({ filters, select })` gives, read through the index (`useKeyedRead`). */
export function useKeyedMutationState<TResult>({
  filters,
  select,
}: {
  readonly filters: KeyedMutationFilters;
  readonly select: (mutation: Mutation) => TResult;
}): TResult[] {
  return useKeyedRead(filters, (entries) => selected(entries, filters, select));
}

/** Whether any mutation that `filters` keep is pending: what `useIsMutating(filters) > 0` gives,
 *  read through the index (`useKeyedRead`). */
export function useAnyPendingMutation(filters: PendingMutationFilters): boolean {
  return useKeyedRead(filters, (entries) => anyPendingIn(entries, filters.predicate));
}
