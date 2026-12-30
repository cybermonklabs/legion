import {
  hashKey,
  onlineManager,
  type QueryClient,
  type QueryKey,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useSyncExternalStore } from "react";

import { holdHandOff, pressSaveOut, type WritePress } from "../components/focus-place";
import { NETWORK_ERROR_MESSAGE, REQUEST_DEADLINE_MS, requestTimeoutMessage } from "./client";
import { notingReads, untilAnswered } from "./query-client";

export function unsettledReason(deadlineMs: number): string {
  return onlineManager.isOnline() ? requestTimeoutMessage(deadlineMs) : NETWORK_ERROR_MESSAGE;
}

export function readWithinBound(read: Promise<unknown>): Promise<string | undefined> {
  const { promise, resolve } = Promise.withResolvers<string | undefined>();
  const bound = setTimeout(
    () => resolve(unsettledReason(REQUEST_DEADLINE_MS)),
    REQUEST_DEADLINE_MS
  );
  const settled = () => {
    clearTimeout(bound);
    resolve(undefined);
  };
  read.then(settled, settled);
  return promise;
}

export function pressThroughReads<T>(client: QueryClient, press: WritePress, read: () => T): T {
  const reads: Promise<void>[] = [];
  const own = notingReads(client, reads, read);
  if (own instanceof Promise) reads.push(own.catch(() => undefined));
  if (reads.length > 0) {
    const out = pressSaveOut(press);
    void Promise.all(reads).then(() => out(true));
  }
  return own;
}

interface BoundHold {
  readonly row: string | undefined;
  readonly holding: boolean;
  readonly unsettled: string | undefined;
  readonly read: Promise<unknown>;
}

class BoundHolds {
  readonly #holds = new Map<string, BoundHold>();
  readonly #listeners = new Map<string, Set<() => void>>();

  subscribe(hash: string, listener: () => void): () => void {
    let listeners = this.#listeners.get(hash);
    if (listeners === undefined) {
      listeners = new Set();
      this.#listeners.set(hash, listeners);
    }
    listeners.add(listener);
    return () => {
      listeners.delete(listener);
      if (listeners.size > 0) return;
      this.#listeners.delete(hash);
      const hold = this.#holds.get(hash);
      if (hold !== undefined && !hold.holding && hold.unsettled === undefined) {
        this.#holds.delete(hash);
      }
    };
  }

  latest(hash: string): BoundHold | undefined {
    return this.#holds.get(hash);
  }

  async wait(hash: string, row: string | undefined, read: Promise<unknown>): Promise<void> {
    this.#keep(hash, { holding: true, read, row, unsettled: undefined });
    const unsettled = await readWithinBound(read);
    if (this.#holds.get(hash)?.read !== read) return;
    this.#keep(hash, { holding: false, read, row, unsettled });
    if (unsettled === undefined) return;
    const settled = () => {
      if (this.#holds.get(hash)?.read === read) {
        this.#keep(hash, { holding: false, read, row, unsettled: undefined });
      }
    };
    read.then(settled, settled);
  }

  #keep(hash: string, hold: BoundHold): void {
    const listeners = this.#listeners.get(hash);
    if (listeners === undefined && !hold.holding && hold.unsettled === undefined) {
      this.#holds.delete(hash);
    } else {
      this.#holds.set(hash, hold);
    }
    for (const listener of listeners ?? []) listener();
  }
}

const stores = new WeakMap<QueryClient, BoundHolds>();

function boundHoldsOf(client: QueryClient): BoundHolds {
  let store = stores.get(client);
  if (store === undefined) {
    store = new BoundHolds();
    stores.set(client, store);
  }
  return store;
}

/** Runs `end`, which ends a press, once `read` has settled and each drawn query under `readKey` has
 *  an answer. */
export function endAfterRead(
  client: QueryClient,
  readKey: QueryKey,
  read: Promise<unknown>,
  end: () => void
): void {
  const answered = () =>
    Promise.all(
      client
        .getQueryCache()
        .findAll({ queryKey: readKey, type: "active" })
        .map(({ queryHash }) => untilAnswered(client, queryHash))
    );
  void read
    .catch(() => undefined)
    .then(answered)
    .then(end);
}

async function holdRead(
  client: QueryClient,
  holds: BoundHolds,
  readKey: QueryKey,
  row: string | undefined,
  read: Promise<unknown>,
  press: WritePress
): Promise<void> {
  const answered = holdHandOff(press);
  try {
    await holds.wait(hashKey(readKey), row, read);
  } finally {
    const out = pressSaveOut(press);
    endAfterRead(client, readKey, read, () => out(true));
    answered();
  }
}

export function holdReadThrough(
  client: QueryClient,
  readKey: QueryKey,
  read: Promise<unknown>,
  press: WritePress
): Promise<void> {
  return holdRead(client, boundHoldsOf(client), readKey, undefined, read, press);
}

function useUnsettledRead(
  readKey: QueryKey
): readonly [
  latest: BoundHold | undefined,
  holdThrough: (
    row: string | undefined,
    read: Promise<unknown>,
    press: WritePress
  ) => Promise<void>,
] {
  const client = useQueryClient();
  const holds = boundHoldsOf(client);
  const hash = hashKey(readKey);
  const subscribe = useCallback(
    (listener: () => void) => holds.subscribe(hash, listener),
    [hash, holds]
  );
  const snapshot = () => holds.latest(hash);
  const latest = useSyncExternalStore(subscribe, snapshot, snapshot);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `hash` is `readKey` by value, and a caller may write the key anew at each render
  const holdThrough = useCallback(
    (row: string | undefined, read: Promise<unknown>, press: WritePress) =>
      holdRead(client, holds, readKey, row, read, press),
    [client, hash, holds]
  );
  return [latest, holdThrough];
}

export function useReadBound(
  readKey: QueryKey
): readonly [
  unsettled: string | undefined,
  holdThrough: (read: Promise<unknown>, press: WritePress) => Promise<void>,
  holding: boolean,
] {
  const [latest, holdRowThrough] = useUnsettledRead(readKey);
  const holdThrough = useCallback(
    (read: Promise<unknown>, press: WritePress) => holdRowThrough(undefined, read, press),
    [holdRowThrough]
  );
  const own = latest?.row === undefined ? latest : undefined;
  return [own?.unsettled, holdThrough, own?.holding ?? false];
}

export type ListReadHold = (
  row: string,
  read: Promise<unknown>,
  press: WritePress
) => Promise<void>;

export function useListReadBound(
  readKey: QueryKey
): readonly [unsettledOf: (row: string) => string | undefined, holdThrough: ListReadHold] {
  const [latest, holdThrough] = useUnsettledRead(readKey);
  return [(row) => (latest?.row === row ? latest.unsettled : undefined), holdThrough];
}
