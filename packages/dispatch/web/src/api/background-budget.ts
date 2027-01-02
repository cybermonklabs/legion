import { sleep } from "@legion/contracts/dispatch-api-constants";
import { committed, settled } from "@legion/proof-editor/indexed-db";
import { focusManager } from "@tanstack/react-query";

import { BACKGROUND_BURST, type StartBudget } from "./read-purpose";

export const BACKGROUND_REFILL_MS = 750;

const NAME = "dispatch-background-reads";
const STORE = "starts";
const RECORD = "left";
const STORAGE_ANSWER_MS = 10_000;

interface Bucket {
  readonly at: number;
  readonly left: number;
}

interface Taken {
  readonly bucket: Bucket;
  readonly granted: number;
  readonly waitMs: number;
}

function bucketOf(kept: unknown): Bucket | undefined {
  if (typeof kept !== "object" || kept === null) return undefined;
  const { at, left } = kept as Partial<Bucket>;
  return Number.isFinite(at) && Number.isFinite(left) ? (kept as Bucket) : undefined;
}

function take(kept: Bucket | undefined, now: number, costs: readonly number[]): Taken {
  const { at, left } = kept ?? { at: now, left: BACKGROUND_BURST };
  const refilled = Math.max(0, left) + Math.max(0, now - at) / BACKGROUND_REFILL_MS;
  const ready = Math.min(BACKGROUND_BURST, refilled);
  let granted = 0;
  for (const cost of costs) {
    if (granted + cost > ready) break;
    granted += cost;
  }
  const [first] = costs;
  return {
    bucket: { at: now, left: ready - granted },
    granted,
    waitMs:
      first === undefined || granted > 0 ? 0 : Math.ceil((first - ready) * BACKGROUND_REFILL_MS),
  };
}

function openDatabase(closed: () => void): Promise<IDBDatabase> {
  const { promise, reject, resolve } = Promise.withResolvers<IDBDatabase>();
  const request = globalThis.indexedDB.open(NAME, 1);
  request.onupgradeneeded = () => {
    request.result.createObjectStore(STORE);
  };
  request.onsuccess = () => {
    request.result.onclose = closed;
    resolve(request.result);
  };
  request.onerror = () => reject(request.error);
  return promise;
}

function calledOff(signal: AbortSignal): Promise<never> {
  const { promise, reject } = Promise.withResolvers<never>();
  signal.addEventListener("abort", () => reject(signal.reason), { once: true });
  return promise;
}

async function pageShown(signal: AbortSignal | undefined): Promise<void> {
  if (focusManager.isFocused()) return;
  const { promise, resolve } = Promise.withResolvers<void>();
  const stop = focusManager.subscribe((focused) => {
    if (focused) resolve();
  });
  try {
    await (signal === undefined ? promise : Promise.race([promise, calledOff(signal)]));
  } finally {
    stop();
  }
}

export class BackgroundBudget implements StartBudget {
  #locks: LockManager | undefined = navigator.locks;
  #database: Promise<IDBDatabase> | undefined;
  #storageFailed = false;
  #own: Bucket | undefined;
  readonly #next: (() => Promise<unknown>)[] = [];
  readonly #later: (() => Promise<unknown>)[] = [];
  #serving = false;

  claim(costs: () => readonly number[], signal?: AbortSignal, next = false): Promise<number> {
    if (signal?.aborted === true) return Promise.reject(signal.reason);
    const { promise: turn, resolve } = Promise.withResolvers<number>();
    (next ? this.#next : this.#later).push(() => {
      const claimed = signal?.aborted === true ? Promise.resolve(0) : this.#claim(costs, signal);
      resolve(claimed);
      return claimed.catch(() => undefined);
    });
    if (!this.#serving) void this.#serve();
    return signal === undefined ? turn : Promise.race([turn, calledOff(signal)]);
  }

  async #serve(): Promise<void> {
    this.#serving = true;
    for (;;) {
      const claim = this.#next.shift() ?? this.#later.shift();
      if (claim === undefined) break;
      await claim();
    }
    this.#serving = false;
  }

  async #claim(costs: () => readonly number[], signal: AbortSignal | undefined): Promise<number> {
    for (;;) {
      await pageShown(signal);
      const hidden = new AbortController();
      const stop = focusManager.subscribe((focused) => {
        if (!focused) hidden.abort();
      });
      const ends = signal === undefined ? hidden.signal : AbortSignal.any([signal, hidden.signal]);
      try {
        return await this.#inTurn(ends, () => this.#granted(costs, ends));
      } catch (error) {
        if (signal?.aborted === true || !hidden.signal.aborted) throw error;
      } finally {
        stop();
      }
    }
  }

  async #inTurn(signal: AbortSignal, run: () => Promise<number>): Promise<number> {
    if (this.#locks !== undefined) {
      try {
        return await this.#locks.request(NAME, { signal }, run);
      } catch (error) {
        if (signal.aborted) throw error;
        this.#locks = undefined;
      }
    }
    return run();
  }

  async #granted(costs: () => readonly number[], signal: AbortSignal): Promise<number> {
    for (;;) {
      const { granted, waitMs } = await this.#take(costs);
      if (waitMs === 0) return granted;
      await sleep(Math.min(waitMs, BACKGROUND_REFILL_MS), signal);
    }
  }

  async #take(costs: () => readonly number[]): Promise<Taken> {
    if (!this.#storageFailed) {
      const bound = new AbortController();
      try {
        const late = sleep(STORAGE_ANSWER_MS, bound.signal).then(() => {
          throw new Error(`no answer in ${STORAGE_ANSWER_MS} ms`);
        });
        return await Promise.race([this.#takeShared(costs), late]);
      } catch (error) {
        this.#storageFailed = true;
        this.#own = { at: Date.now(), left: 0 };
        console.error("IndexedDB refused the budget the tabs share; this tab keeps its own", error);
      } finally {
        bound.abort();
      }
    }
    const taken = take(this.#own, Date.now(), costs());
    this.#own = taken.bucket;
    return taken;
  }

  async #takeShared(costs: () => readonly number[]): Promise<Taken> {
    this.#database ??= openDatabase(() => {
      this.#database = undefined;
    });
    const transaction = (await this.#database).transaction(STORE, "readwrite");
    const store = transaction.objectStore(STORE);
    const decided = settled(store.get(RECORD)).then((kept) => {
      const taken = take(bucketOf(kept), Date.now(), costs());
      store.put(taken.bucket, RECORD);
      return taken;
    });
    const [taken] = await Promise.all([decided, committed(transaction)]);
    return taken;
  }
}
