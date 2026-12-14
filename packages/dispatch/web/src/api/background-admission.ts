import { type Sleep, sleep } from "@legion/contracts/dispatch-api-constants";
import { focusManager } from "@tanstack/react-query";

/**
 * The one budget of background starts a browser shares across its tabs: a background read - one
 * no person asked for, such as a refresh an event caused - starts only once this admission hands
 * it a start, so every tab of one browser together starts at most 109 in any rolling minute, a
 * margin that keeps the server's own count of that browser's background requests at or below 120
 * a minute while the time each spends on its way there varies. Initial, interactive and write
 * requests never ask. It knows nothing of queries or HTTP: it hands out starts.
 *
 * The budget is a token bucket of `ADMISSION_CAPACITY` tokens, refilled one token each
 * `ADMISSION_REFILL_MS`, held in one record every tab reads and writes: one IndexedDB database,
 * one object store, one key (`ADMISSION_DATABASE`, `ADMISSION_STORE`, `ADMISSION_KEY`). A start
 * takes a token it finds there, never one still to come (`decideAdmission`), and each claim's
 * read, decision and write is one short read-write transaction, so no two claims of any tabs take
 * the same token, and none stays open through a wait.
 *
 * Where the browser has Web Locks (`navigator.locks`, a secure origin), one exclusive lock
 * (`ADMISSION_LOCK`) gives the tabs first-come order: a tab holds it through its wait for a token,
 * the record's update and the request's start - the caller says when it handed the request to
 * transport (`Admission.started`) - and never through the response; then it asks for it again
 * behind every tab already waiting. A tab with one targeted correction behind another tab's
 * backlog therefore starts within (waiting tabs + 1) x 570 ms. A request called off while its
 * claim waits for the lock withdraws the request for it; a tab that closes gives it back.
 *
 * Where it has none (a plain-HTTP origin), the transaction alone guards the record: a claim
 * denied a token waits until the time the next one is ready, as the decision answered, and tries
 * again. Every tab still shares the one record and the bound holds, but nothing orders the tabs
 * there: which of several tabs whose waits end together takes the token is the order their
 * transactions reach IndexedDB. No lock is no storage error, and refresh goes on without one.
 *
 * Each tab keeps its own waiting requests and has at most one claim out at a time - one lock
 * request, waiting or held, and one transaction at once - however many requests wait: when that
 * claim is granted it starts the next waiting request, a `targeted` one before any `recovery` one,
 * oldest first within each. A `recovery` request is a read of the whole-cache refresh after an
 * incomplete replay; a `targeted` one is any other background read - an event's read, a timed
 * poll, a timer's or an owner's read - and all of them take one oldest-first order. The claim
 * reads each request's origin as it picks, so a `recovery` request whose read a targeted refresh
 * reached while it waited (`AdmissionRequest.targeted`) is picked as a `targeted` one, in the
 * place its age gives it. Then it claims again for the next. It never wakes every waiting request
 * to poll storage.
 *
 * A hidden page (TanStack's `focusManager`, the refresh scheduler's own test of visibility,
 * `api/query-refresh.ts`) claims nothing: its claim out is called off, its requests keep waiting,
 * and it claims again once the page is shown.
 *
 * Storage that refuses - IndexedDB absent, refusing to open, or refusing the record's transaction
 * - holds every background request: none starts, and the page is told once
 * (`onStorageRefused`), to show it. Only background requests ever wait here, so writes, initial
 * and interactive reads never meet it.
 */

/** How many tokens the bucket holds: how many background requests an idle browser starts at
 *  once. */
export const ADMISSION_CAPACITY = 4;

/** How long the bucket takes to refill one token. With `ADMISSION_CAPACITY` it permits at most
 *  floor(4 + 60 000 / 570) = 109 starts in any rolling minute on a steady clock: 11 under the 120
 *  a minute the server counts, a margin for the time each request takes to reach it, which
 *  varies. */
export const ADMISSION_REFILL_MS = 570;

/** The Web Lock every tab of the browser takes in turn for its claim. */
export const ADMISSION_LOCK = "dispatch-background-admission";

/** Where the browser keeps its one record (`AdmissionRecord`): one database, one object store,
 *  one key, read and written alike with Web Locks and without. */
export const ADMISSION_DATABASE = "dispatch-background-admission";
export const ADMISSION_STORE = "budget";
export const ADMISSION_KEY = "bucket";

/** The bucket as the record keeps it: the tokens it held, fractional, when it was last written,
 *  in milliseconds since the epoch on the clock of the page that wrote it. */
export interface AdmissionRecord {
  readonly tokens: number;
  readonly updatedAt: number;
}

/** What a claim decides: a token taken, or the time the next one is ready. Either way `record` is
 *  the bucket to write back, refilled to now. */
export type AdmissionDecision =
  | { readonly granted: true; readonly record: AdmissionRecord }
  | { readonly granted: false; readonly readyAt: number; readonly record: AdmissionRecord };

/** How far short of a whole token the bucket may be and still grant one: a token refilled over
 *  exactly 570 ms adds up, in floating point, to a hair under 1. */
const TOKEN_SLACK = 1e-9;

/**
 * The decision of one claim over the stored record (`undefined` where none was ever written, or
 * what is stored is not a record) at `now`. The bucket refills by the time since its last write,
 * one token each `ADMISSION_REFILL_MS`, up to `ADMISSION_CAPACITY`; with a token there, one is
 * taken, and otherwise the answer is when the next one is ready. A stored time later than `now` -
 * the clock stepped backwards since that write, in this tab or the one that wrote it - is read as
 * `now`, and the record written back says `now`: the next token is at most 570 ms away, where a
 * refill counted from the later time would hold every start for as long as the clock stepped.
 * Tokens stored below zero are read as none. The record is written back on a denial as well, so a
 * time read as `now` is kept as `now`.
 */
export function decideAdmission(
  stored: AdmissionRecord | undefined,
  now: number
): AdmissionDecision {
  if (stored === undefined) {
    return { granted: true, record: { tokens: ADMISSION_CAPACITY - 1, updatedAt: now } };
  }
  const since = Math.min(stored.updatedAt, now);
  const tokens = Math.min(
    ADMISSION_CAPACITY,
    Math.max(0, stored.tokens) + (now - since) / ADMISSION_REFILL_MS
  );
  if (tokens + TOKEN_SLACK >= 1) {
    return { granted: true, record: { tokens: Math.max(0, tokens - 1), updatedAt: now } };
  }
  return {
    granted: false,
    readyAt: now + Math.ceil((1 - tokens - TOKEN_SLACK) * ADMISSION_REFILL_MS),
    record: { tokens, updatedAt: now },
  };
}

/** The record `value` holds, or `undefined` when it holds none: never written, or written as
 *  something else. */
function recordOf(value: unknown): AdmissionRecord | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  if (!("tokens" in value) || !("updatedAt" in value)) return undefined;
  const { tokens, updatedAt } = value;
  return typeof tokens === "number" &&
    Number.isFinite(tokens) &&
    typeof updatedAt === "number" &&
    Number.isFinite(updatedAt)
    ? { tokens, updatedAt }
    : undefined;
}

/** Why a background request waits: a read of the whole-cache refresh after an incomplete replay
 *  (`recovery`), or any other background read (`targeted`) - an event's read, a timed poll, a
 *  timer's or an owner's read. A `targeted` request starts before any `recovery` one, and the
 *  requests of one origin start oldest first. */
export type AdmissionOrigin = "targeted" | "recovery";

export interface AdmissionRequest {
  readonly origin: AdmissionOrigin;
  /** Makes the request a `targeted` one once it aborts, while it still waits: a targeted refresh
   *  reached the read it starts. */
  readonly targeted?: AbortSignal;
  /** Calls the request off while it waits: its query removed, its fetch given up or replaced, a
   *  sign-out, a promotion to a read a person asked for. */
  readonly signal?: AbortSignal;
}

/** One start handed out. */
export interface Admission {
  /** Says the request was handed to transport, right after the caller did so: with Web Locks it
   *  lets go of the lock, which the start held until then, so the next tab's claim goes on while
   *  this request's response is still out; without them it does nothing. A caller that decides,
   *  once admitted, not to send after all calls it too: until it is called every tab's background
   *  requests wait. A second call does nothing. */
  started(): void;
}

/** Whether the page is shown, and word when that changes: TanStack's `focusManager` is one. */
export interface PageVisibility {
  isFocused(): boolean;
  subscribe(listener: (focused: boolean) => void): () => void;
}

/** Everything the admission reads of its page, each given rather than reached for, so a test
 *  drives each, as `SignInChannel` is given `navigator.locks`. */
export interface AdmissionDependencies {
  /** The browser's Web Locks (`navigator.locks`); `undefined` where it has none. */
  readonly locks: LockManager | undefined;
  /** The browser's IndexedDB (`globalThis.indexedDB`); `undefined` where it has none. */
  readonly indexedDB: IDBFactory | undefined;
  /** The time, in milliseconds since the epoch. */
  readonly now: () => number;
  /** A timed wait that rejects with the signal's reason, at once, when the signal aborts. */
  readonly wait: Sleep;
  readonly visibility: PageVisibility;
}

/** One request waiting here for its start. */
interface Waiting {
  /** Whether it is a `targeted` request now: asked as one, or made one since. */
  readonly targeted: () => boolean;
  readonly admit: (admission: Admission) => void;
  /** Stops listening for the request being called off: it was admitted. */
  readonly forget: () => void;
}

/** How one claim's transaction ended. */
type Claimed =
  /** A token was taken and a waiting request admitted; `started` settles once that request was
   *  handed to transport. */
  | { readonly kind: "granted"; readonly started: Promise<void> }
  /** No token: the next is ready at `readyAt`. */
  | { readonly kind: "denied"; readonly readyAt: number }
  /** Nothing to admit any more, or the claim was called off: the record is as it was. */
  | { readonly kind: "ended" }
  | { readonly kind: "refused"; readonly error: unknown };

/** What a request admitted without Web Locks is handed: there is no lock to let go of. */
const UNLOCKED: Admission = { started: () => undefined };

const REFUSED = "Background reads are held: IndexedDB refused the shared budget of their starts";

/** The database of the record, created as it is first opened. */
function openDatabase(factory: IDBFactory | undefined): Promise<IDBDatabase> {
  if (factory === undefined) return Promise.reject(new Error("this browser has no IndexedDB"));
  let request: IDBOpenDBRequest;
  try {
    request = factory.open(ADMISSION_DATABASE, 1);
  } catch (error) {
    return Promise.reject(error);
  }
  const { promise, resolve, reject } = Promise.withResolvers<IDBDatabase>();
  request.onupgradeneeded = () => {
    request.result.createObjectStore(ADMISSION_STORE);
  };
  request.onsuccess = () => resolve(request.result);
  request.onerror = () => reject(request.error);
  return promise;
}

/** One tab's coordinator of its background starts (the module's comment says how). */
export class BackgroundAdmission {
  readonly #page: AdmissionDependencies;
  /** The tab's requests waiting for a start, oldest first. */
  readonly #waiting: Waiting[] = [];
  /** The tab's one claim out, which calling off ends. */
  #claim: AbortController | undefined;
  /** The record's database, opened by the first claim and kept for every later one. */
  #database: Promise<IDBDatabase | undefined> | undefined;
  #refused = false;
  readonly #refusalListeners = new Set<() => void>();
  /** The subscription to the page's visibility, held while a request waits and only then. */
  #unwatch: (() => void) | undefined;

  constructor(page: AdmissionDependencies) {
    this.#page = page;
  }

  /** Waits for the start of one background request, and settles once it may start: it then
   *  starts at once, and calls `Admission.started` once handed to transport. It rejects with the
   *  signal's reason, at once, when `request.signal` aborts first, and then takes no token and
   *  leaves no claim behind. */
  admit(request: AdmissionRequest): Promise<Admission> {
    const { origin, signal, targeted } = request;
    if (signal?.aborted === true) return Promise.reject(signal.reason);
    const { promise, resolve, reject } = Promise.withResolvers<Admission>();
    const calledOff = () => {
      const at = this.#waiting.indexOf(waiting);
      if (at !== -1) this.#waiting.splice(at, 1);
      // With no request left to start the claim has nothing to claim for: it is called off, which
      // withdraws its request for the lock, ends its wait for a token and rolls back its
      // transaction, so the token stays in the bucket.
      if (this.#waiting.length === 0) {
        this.#claim?.abort();
        this.#stopWatching();
      }
      reject(signal?.reason);
    };
    const waiting: Waiting = {
      admit: resolve,
      forget: () => signal?.removeEventListener("abort", calledOff),
      targeted: () => origin === "targeted" || targeted?.aborted === true,
    };
    signal?.addEventListener("abort", calledOff, { once: true });
    this.#waiting.push(waiting);
    this.#watch();
    this.#claimIfDue();
    return promise;
  }

  /** Tells `listener` once that storage refused, and with it that background requests are held
   *  for the rest of the page's life: at once if it already has. Returns its unsubscribe. */
  onStorageRefused(listener: () => void): () => void {
    if (this.#refused) {
      listener();
      return () => undefined;
    }
    this.#refusalListeners.add(listener);
    return () => {
      this.#refusalListeners.delete(listener);
    };
  }

  /** Whether storage refused, and with it every background request is held for the rest of the
   *  page's life: what a notice drawn from it reads as it renders, `onStorageRefused` telling it
   *  when that changes. */
  get storageRefused(): boolean {
    return this.#refused;
  }

  /** Listens to the page's visibility while requests wait: hidden, the claim out is called off;
   *  shown, the tab claims again. */
  #watch(): void {
    if (this.#unwatch !== undefined) return;
    this.#unwatch = this.#page.visibility.subscribe((focused) => {
      if (focused) this.#claimIfDue();
      else this.#claim?.abort();
    });
  }

  #stopWatching(): void {
    this.#unwatch?.();
    this.#unwatch = undefined;
  }

  /** Starts the tab's one claim, unless one is out, nothing waits, storage refused, or the page is
   *  hidden. A claim that ends claims again for what still waits. */
  #claimIfDue(): void {
    if (
      this.#claim !== undefined ||
      this.#refused ||
      this.#waiting.length === 0 ||
      !this.#page.visibility.isFocused()
    ) {
      return;
    }
    const claim = new AbortController();
    this.#claim = claim;
    void this.#claimed(claim.signal).finally(() => {
      this.#claim = undefined;
      this.#claimIfDue();
    });
  }

  /** One claim, until it admits a request, is called off, or meets refusing storage. */
  async #claimed(signal: AbortSignal): Promise<void> {
    this.#database ??= openDatabase(this.#page.indexedDB).catch((error: unknown) => {
      this.#refuse(error);
      return undefined;
    });
    const database = await this.#database;
    if (database === undefined || signal.aborted) return;
    const locks = this.#page.locks;
    if (locks === undefined) {
      await this.#turns(database, signal, false);
      return;
    }
    try {
      await locks.request(ADMISSION_LOCK, { signal }, () => this.#turns(database, signal, true));
    } catch (error) {
      // Called off while it waited for the lock: the request for it was withdrawn. A lock manager
      // that refuses for any other reason - the origin's storage refused - holds the background
      // requests as refusing storage does, rather than claiming again at once.
      if (!signal.aborted) this.#refuse(error);
    }
  }

  /** The claim's transactions, and its waits for a token between them, until one admits a
   *  request. With the lock (`locked`), it settles once that request was handed to transport, so
   *  the lock is held until then and let go of with it. */
  async #turns(database: IDBDatabase, signal: AbortSignal, locked: boolean): Promise<void> {
    while (!signal.aborted) {
      const claimed = await this.#transact(database, signal, locked);
      if (claimed.kind === "granted") {
        await claimed.started;
        return;
      }
      if (claimed.kind === "refused") {
        this.#refuse(claimed.error);
        return;
      }
      if (claimed.kind === "ended") return;
      try {
        await this.#page.wait(Math.max(0, claimed.readyAt - this.#page.now()), signal);
      } catch {
        // Called off during the wait: its timer went with it.
        return;
      }
    }
  }

  /**
   * One read-write transaction of the record: read it, decide, write it back. The decision is made
   * only while a request waits, and the waiting request is chosen once the transaction has
   * committed: a request called off meanwhile is passed over, and when it was the last, the claim
   * is called off and the transaction rolled back, so it takes no token. A call-off that comes
   * once IndexedDB is already committing is too late to roll back: the token goes to the next
   * waiting request, or, with none, is spent unused, which never adds a start.
   */
  #transact(database: IDBDatabase, signal: AbortSignal, locked: boolean): Promise<Claimed> {
    const { promise, resolve } = Promise.withResolvers<Claimed>();
    let decision: AdmissionDecision | undefined;
    let transaction: IDBTransaction;
    try {
      transaction = database.transaction(ADMISSION_STORE, "readwrite");
      const store = transaction.objectStore(ADMISSION_STORE);
      const read = store.get(ADMISSION_KEY);
      read.onsuccess = () => {
        if (signal.aborted || this.#waiting.length === 0) return;
        decision = decideAdmission(recordOf(read.result), this.#page.now());
        store.put(decision.record, ADMISSION_KEY);
      };
    } catch (error) {
      return Promise.resolve({ error, kind: "refused" });
    }
    const rollBack = () => {
      try {
        transaction.abort();
      } catch {
        // Already committing: `oncomplete` admits the next waiting request, if one is left.
      }
    };
    signal.addEventListener("abort", rollBack, { once: true });
    transaction.oncomplete = () => {
      signal.removeEventListener("abort", rollBack);
      if (decision === undefined) resolve({ kind: "ended" });
      else if (!decision.granted) resolve({ kind: "denied", readyAt: decision.readyAt });
      else resolve({ kind: "granted", started: this.#admitNext(locked) });
    };
    transaction.onabort = () => {
      signal.removeEventListener("abort", rollBack);
      resolve(signal.aborted ? { kind: "ended" } : { error: transaction.error, kind: "refused" });
    };
    return promise;
  }

  /** Admits the next waiting request - the oldest `targeted` one, by its origin now, else the
   *  oldest - and answers when it was handed to transport: with the lock, once its `started` is
   *  called; without, at once. */
  #admitNext(locked: boolean): Promise<void> {
    const targeted = this.#waiting.findIndex((waiting) => waiting.targeted());
    const [next] = this.#waiting.splice(targeted === -1 ? 0 : targeted, 1);
    if (this.#waiting.length === 0) this.#stopWatching();
    if (next === undefined) return Promise.resolve();
    next.forget();
    if (!locked) {
      next.admit(UNLOCKED);
      return Promise.resolve();
    }
    const { promise, resolve } = Promise.withResolvers<void>();
    next.admit({ started: () => resolve() });
    return promise;
  }

  /** Holds every background request from now on, and says so once: in the console, with what
   *  refused, and to each listener. */
  #refuse(error: unknown): void {
    if (this.#refused) return;
    this.#refused = true;
    console.error(REFUSED, error);
    for (const listener of [...this.#refusalListeners]) listener();
  }
}

/** The page's one admission, built from the page's own: its IndexedDB, its Web Locks (`null` where
 *  nothing implements them, and absent outside a secure context, as for `SignInChannel` in
 *  `app.tsx`), its clock, a timer, and TanStack's `focusManager`, the visibility the refresh
 *  scheduler reads. Nothing is opened or claimed until a request first waits. */
export const backgroundAdmission = new BackgroundAdmission({
  indexedDB: globalThis.indexedDB as IDBFactory | undefined,
  locks: typeof navigator === "undefined" ? undefined : (navigator.locks ?? undefined),
  now: () => Date.now(),
  visibility: focusManager,
  wait: sleep,
});
