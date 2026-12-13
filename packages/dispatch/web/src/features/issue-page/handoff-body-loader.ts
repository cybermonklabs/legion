import { HANDOFF_BODIES_MAX_IDS } from "@legion/contracts/dispatch-api-limits";
import {
  notifyManager,
  type QueryClient,
  QueryObserver,
  queryOptions,
  skipToken,
} from "@tanstack/react-query";

import { api } from "../../api/client";
import type { HandoffBodies, HandoffBody } from "../../api/types";

/** How long after an answer is drawn the ids it left, and the entries past one request's
 *  `HANDOFF_BODIES_MAX_IDS`, are asked for where the reader has not scrolled (R6). */
const LEFT_WAIT_MS = 2_000;

export function handoffBodyKey(id: string): readonly ["handoff-body", string] {
  return ["handoff-body", id];
}

export type HeldHandoffBody = HandoffBody & { readonly body: string };

/** The query a handoff's body is held under: no read of its own, as only the loader sets its
 *  data (`HandoffBodyLoader`), and the cache's default time, 5 minutes after the last entry that
 *  drew it stopped observing it. An entry draws its body through this query, so a body stays while
 *  it is drawn, and the bodies held are those drawn lately, not every body the tab ever read. */
export function handoffBodyQuery(id: string) {
  return queryOptions<HeldHandoffBody>({
    queryFn: skipToken,
    queryKey: handoffBodyKey(id),
  });
}

export interface HandoffBodyState {
  readonly failures: number;
  readonly reading: boolean;
}

const IDLE: HandoffBodyState = { failures: 0, reading: false };

type Standing = "queued" | "out" | "waiting" | "requeued";

/**
 * The reads of the bodies of the handoffs the issue's history draws (the plan's D13 and its table
 * B), with no DOM in it: the history tells it which handoff entries are within one screen of
 * Details' view (`band`), that the reader scrolled (`scrolled`), that an answer was drawn
 * (`drawn`), that the history landed (`landed`) and that a Retry was pressed (`retry`), and it
 * asks for the bodies by `api.getHandoffBodies`, one request out at a time, each for at most
 * `HANDOFF_BODIES_MAX_IDS` ids.
 *
 * It sends nothing before the history's own landing, which can name the handoff an address
 * follows: that id leads the first request. An entry that comes into the band is asked for at
 * once, or as the request out answers, with every other that came in meanwhile. The ids past one
 * request's limit, and the ids an answer left to keep within `HANDOFF_BODIES_MAX_BYTES`, are asked
 * for at the reader's next scroll, or `LEFT_WAIT_MS` after an answer is drawn, and only while
 * their entries are still in the observer's band and eligible in the current layout. Layout can
 * defer a waiting id without removing it from the band; a later scroll checks it again. An entry
 * the observer reports outside the band is dropped, and asked for at once when it comes back.
 * A failed request fails each id it asked for, and an answer's `null` fails its id; a Retry asks
 * again for every id of that failure still in the band, its own among them.
 *
 * A body is kept in the query cache under `handoffBodyKey` while an entry draws it and for the
 * cache's 5 minutes after (`handoffBodyQuery`), and a version never changes once written, so a
 * body held is not asked for again, by this loader or by the next one. The loader keeps nothing
 * of a body it has put there: whether one is held is read from the cache at each turn (`#held`),
 * so a body the cache let go is asked for again, as one never read, once its entry is drawn in
 * the band again. `close` ends it as Details shuts: it sends nothing more and clears its timer,
 * and an answer still out is kept when it comes.
 */
export class HandoffBodyLoader {
  readonly #issueKey: string;
  readonly #client: QueryClient;
  readonly #eligibleLeft: ((ids: readonly string[]) => readonly string[]) | undefined;
  #band: readonly string[] = [];
  #inBand: ReadonlySet<string> = new Set();
  #bandTold = false;
  #landed = false;
  #closed = false;
  readonly #standing = new Map<string, Standing>();
  readonly #first = new Set<string>();
  readonly #failed = new Map<string, { readonly count: number; readonly failure: number }>();
  #failures = 0;
  #out = false;
  #undrawn = false;
  #timer: ReturnType<typeof setTimeout> | undefined;
  readonly #states = new Map<string, HandoffBodyState>();
  readonly #listeners = new Set<() => void>();

  /** `eligibleLeft` is a pure layout filter for previously waiting ids, evaluated only when
   *  their request can send. It neither changes the observer's band nor starts a read. Ids it
   *  excludes remain waiting for a later scroll or drawn-answer wait. */
  constructor(
    issueKey: string,
    client: QueryClient,
    eligibleLeft?: (ids: readonly string[]) => readonly string[]
  ) {
    this.#issueKey = issueKey;
    this.#client = client;
    this.#eligibleLeft = eligibleLeft;
  }

  /** The handoffs whose entries are within one screen of Details' view, in the order drawn. */
  band(ids: readonly string[]): void {
    this.#band = ids;
    this.#inBand = new Set(ids);
    this.#bandTold = true;
    let changed = false;
    for (const [id, standing] of this.#standing) {
      if (standing !== "out" && !this.#inBand.has(id) && !this.#first.has(id)) {
        this.#standing.delete(id);
        changed = true;
      }
    }
    for (const id of ids) {
      if (this.#standing.has(id) || this.#failed.has(id) || this.#held(id)) continue;
      this.#standing.set(id, "queued");
      changed = true;
    }
    if (changed) this.#changed();
    this.#send();
  }

  scrolled(): void {
    this.#askLeft();
  }

  drawn(): void {
    if (!this.#undrawn || this.#closed) return;
    this.#undrawn = false;
    if (this.#timer !== undefined || ![...this.#standing.values()].includes("waiting")) return;
    this.#timer = setTimeout(() => {
      this.#timer = undefined;
      this.#askLeft();
    }, LEFT_WAIT_MS);
  }

  /** The history has landed, on the handoff `first` where an address names one: the loader
   *  starts, with that id first, once the band has been told. */
  landed(first?: string): void {
    if (this.#landed) return;
    this.#landed = true;
    if (first !== undefined && !this.#held(first)) {
      this.#first.add(first);
      this.#standing.set(first, "queued");
      this.#changed();
    }
    this.#send();
  }

  retry(id: string): void {
    const failed = this.#failed.get(id);
    if (this.#closed || failed === undefined || this.#standing.has(id)) return;
    const again = this.#band.filter(
      (other) =>
        other === id ||
        (this.#failed.get(other)?.failure === failed.failure && !this.#standing.has(other))
    );
    for (const each of this.#inBand.has(id) ? again : [id, ...again]) {
      this.#first.add(each);
      this.#standing.set(each, "queued");
    }
    this.#changed();
    this.#send();
  }

  close(): void {
    this.#closed = true;
    clearTimeout(this.#timer);
    this.#timer = undefined;
  }

  subscribe(listener: () => void): () => void {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  /** What the entry of `id` draws of its body's read; the same object until it changes. */
  state(id: string): HandoffBodyState {
    return this.#states.get(id) ?? IDLE;
  }

  #held(id: string): boolean {
    return this.#client.getQueryData(handoffBodyKey(id)) !== undefined;
  }

  #askLeft(): void {
    let changed = false;
    for (const [id, standing] of this.#standing) {
      if (standing === "waiting") {
        this.#standing.set(id, "requeued");
        changed = true;
      }
    }
    if (changed) this.#changed();
    this.#send();
  }

  #send(): void {
    if (this.#closed || this.#out || !this.#landed || !this.#bandTold) return;
    const left = this.#band.filter((id) => this.#standing.get(id) === "requeued");
    const eligible = new Set(left.length === 0 ? [] : (this.#eligibleLeft?.(left) ?? left));
    const ids: string[] = [];
    for (const id of this.#first) {
      if (ids.length < HANDOFF_BODIES_MAX_IDS) ids.push(id);
    }
    const sent = new Set(ids);
    for (const id of this.#band) {
      const standing = this.#standing.get(id);
      if ((standing !== "queued" && standing !== "requeued") || sent.has(id)) continue;
      if (standing === "requeued" && !eligible.has(id)) {
        this.#standing.set(id, "waiting");
        continue;
      }
      if (ids.length < HANDOFF_BODIES_MAX_IDS) {
        ids.push(id);
        sent.add(id);
      } else {
        this.#standing.set(id, "waiting");
      }
    }
    if (ids.length === 0) {
      if (left.length > 0) this.#changed();
      return;
    }
    for (const id of ids) {
      this.#first.delete(id);
      this.#standing.set(id, "out");
    }
    this.#out = true;
    this.#changed();
    api.getHandoffBodies(this.#issueKey, ids).then(
      (answer) => this.#answered(ids, answer),
      () => this.#refused(ids)
    );
  }

  #answered(ids: readonly string[], answer: HandoffBodies): void {
    this.#out = false;
    const answeredIds = new Set<string>();
    let failure: number | undefined;
    for (const entry of answer.bodies ?? []) {
      answeredIds.add(entry.id);
      this.#standing.delete(entry.id);
      if (entry.body === null) {
        failure ??= ++this.#failures;
        this.#fail(entry.id, failure);
      } else {
        this.#keep({ ...entry, body: entry.body });
        this.#failed.delete(entry.id);
      }
    }
    // Each id the answer did not hold is left: `left` names them, in the order asked.
    for (const id of ids) {
      if (answeredIds.has(id)) continue;
      if (this.#inBand.has(id) && !this.#closed) this.#standing.set(id, "waiting");
      else this.#standing.delete(id);
    }
    this.#undrawn = true;
    this.#changed();
    this.#send();
  }

  #refused(ids: readonly string[]): void {
    this.#out = false;
    const failure = ++this.#failures;
    for (const id of ids) {
      this.#standing.delete(id);
      this.#fail(id, failure);
    }
    this.#undrawn = true;
    this.#changed();
    this.#send();
  }

  #fail(id: string, failure: number): void {
    this.#failed.set(id, { count: (this.#failed.get(id)?.count ?? 0) + 1, failure });
  }

  /** Holds `body` under its key: the query is made as `handoffBodyQuery` makes it, with no read
   *  of its own, before the data is set, since `setQueryData` alone would make one with no
   *  `queryFn`, which a refetch of every query would run while no entry observes it. */
  #keep(body: HeldHandoffBody): void {
    const query = handoffBodyQuery(body.id);
    this.#client.getQueryCache().build<HeldHandoffBody>(this.#client, query);
    this.#client.setQueryData(query.queryKey, body);
  }

  #changed(): void {
    const ids = new Set([...this.#states.keys(), ...this.#standing.keys(), ...this.#failed.keys()]);
    for (const id of ids) {
      const standing = this.#standing.get(id);
      const failures = this.#failed.get(id)?.count ?? 0;
      const reading =
        standing === "out" || ((standing === "queued" || standing === "requeued") && failures > 0);
      const held = this.#states.get(id) ?? IDLE;
      if (held.failures === failures && held.reading === reading) continue;
      if (failures === 0 && !reading) this.#states.delete(id);
      else this.#states.set(id, { failures, reading });
    }
    for (const listener of [...this.#listeners]) listener();
  }
}

/** Keeps a drawn body's cache lease and notifications shared by every field that draws it.
 *  The entries need only a stable body snapshot, not a query hook and its options on each render.
 *  Releasing the last field starts the query cache's normal five-minute lifetime. */
export class HandoffBodyReader {
  readonly #client: QueryClient;
  readonly #reads = new Map<
    string,
    { readonly listeners: Set<() => void>; readonly stop: () => void }
  >();

  constructor(client: QueryClient) {
    this.#client = client;
  }

  body(id: string): HeldHandoffBody | undefined {
    return this.#client.getQueryData(handoffBodyKey(id));
  }

  subscribe(id: string, listener: () => void): () => void {
    let read = this.#reads.get(id);
    if (read === undefined) {
      const listeners = new Set<() => void>();
      const observer = new QueryObserver(this.#client, {
        ...handoffBodyQuery(id),
        staleTime: Number.POSITIVE_INFINITY,
      });
      const stop = observer.subscribe(
        notifyManager.batchCalls(() => {
          for (const tell of listeners) tell();
        })
      );
      read = { listeners, stop };
      this.#reads.set(id, read);
    }
    read.listeners.add(listener);
    return () => {
      read.listeners.delete(listener);
      if (read.listeners.size !== 0) return;
      read.stop();
      this.#reads.delete(id);
    };
  }
}
