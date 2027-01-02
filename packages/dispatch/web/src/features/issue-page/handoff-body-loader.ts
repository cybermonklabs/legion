import type { HandoffBodies, HandoffBody } from "@legion/contracts";
import { HANDOFF_BODIES_MAX_IDS } from "@legion/contracts/dispatch-api-limits";
import { type QueryClient, queryOptions, skipToken } from "@tanstack/react-query";
import { api } from "../../api/client";

const LEFT_WAIT_MS = 2_000;

export function handoffBodyKey(id: string): readonly ["handoff-body", string] {
  return ["handoff-body", id];
}

export type HeldHandoffBody = HandoffBody & { readonly body: string };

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
  readonly #failed = new Map<
    string,
    { readonly count: number; readonly error: unknown; readonly failure: number }
  >();
  #failures = 0;
  #out = false;
  #undrawn = false;
  #timer: ReturnType<typeof setTimeout> | undefined;
  readonly #states = new Map<string, HandoffBodyState>();
  readonly #listeners = new Set<() => void>();

  constructor(
    issueKey: string,
    client: QueryClient,
    eligibleLeft?: (ids: readonly string[]) => readonly string[]
  ) {
    this.#issueKey = issueKey;
    this.#client = client;
    this.#eligibleLeft = eligibleLeft;
  }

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

  state(id: string): HandoffBodyState {
    return this.#states.get(id) ?? IDLE;
  }

  error(id: string): unknown {
    return this.#failed.get(id)?.error;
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
      (error: unknown) => this.#refused(ids, error)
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
    const left = new Set(answer.left);
    for (const id of ids) {
      if (answeredIds.has(id)) continue;
      if (left.has(id) && this.#inBand.has(id) && !this.#closed) {
        this.#standing.set(id, "waiting");
        continue;
      }
      this.#standing.delete(id);
      if (!left.has(id)) {
        failure ??= ++this.#failures;
        this.#fail(id, failure);
      }
    }
    this.#undrawn = true;
    this.#changed();
    this.#send();
  }

  #refused(ids: readonly string[], error: unknown): void {
    this.#out = false;
    const failure = ++this.#failures;
    for (const id of ids) {
      this.#standing.delete(id);
      this.#fail(id, failure, error);
    }
    this.#undrawn = true;
    this.#changed();
    this.#send();
  }

  #fail(id: string, failure: number, error?: unknown): void {
    this.#failed.set(id, { count: (this.#failed.get(id)?.count ?? 0) + 1, error, failure });
  }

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
