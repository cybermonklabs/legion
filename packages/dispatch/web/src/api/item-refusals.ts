import type { QueryCacheNotifyEvent, QueryClient, QueryKey } from "@tanstack/react-query";

import { isMissingOrForbidden } from "./client";

export const ASK_THREAD_KEY = "ask-thread";
export const ASK_LOOKUP_KEY = "ask";

const ITEM_KINDS: ReadonlyMap<unknown, string> = new Map([
  [ASK_THREAD_KEY, "ask"],
  [ASK_LOOKUP_KEY, "ask"],
  ["comment", "comment"],
  ["handoff", "handoff"],
]);

/** The item that a read of one item is for - an ask, a comment thread, an issue message, an
 *  agent's message or a handoff, each of which a list row can stand for - or undefined for any
 *  other read. The ask's two reads, its thread and its lookup, are one item. */
export function itemOfRead(queryKey: QueryKey): string | undefined {
  const [kind, ...rest] = queryKey;
  const id = rest.at(-1);
  if (typeof id !== "string") return undefined;
  const named = ITEM_KINDS.get(kind);
  if (named !== undefined) return rest.length === 1 ? `${named}:${id}` : undefined;
  if (kind === "issue-message" && rest.length === 2) return `message:${String(rest[0])}:${id}`;
  if (kind === "agents" && rest.length === 4 && rest[1] === "messages" && rest[2] === "message") {
    return `agent-message:${String(rest[0])}:${id}`;
  }
  return undefined;
}

/** Which items a read answered with 403 or 404, for the whole life of one query client. A
 *  refusal holds until a read of the same item that started after it succeeds: a read that was
 *  already out when the refusal came, or a write into the cache, does not undo it. A page that
 *  takes a refused row away marks its item withdrawn, so a row that a list read from before the
 *  refusal brings back stays away for as long as the refusal holds. A page that goes while the
 *  read of a row it holds is out leaves the item to that read: a 403 or 404 withdraws it, and
 *  any other end of a read of the item, an abort included, forgets it. */
export class ItemRefusals {
  #order = 0;
  #version = 0;
  readonly #client: QueryClient;
  readonly #refused = new Map<string, number>();
  readonly #withdrawn = new Set<string>();
  readonly #left = new Set<string>();
  readonly #started = new Map<string, number>();
  readonly #listeners = new Set<() => void>();

  constructor(client: QueryClient) {
    this.#client = client;
    const cache = client.getQueryCache();
    for (const query of cache.getAll()) {
      const item = itemOfRead(query.queryKey);
      const { error, fetchFailureReason, fetchStatus } = query.state;
      if (item === undefined) continue;
      if (!isMissingOrForbidden(error) && !isMissingOrForbidden(fetchFailureReason)) continue;
      this.#refused.set(item, ++this.#order);
      if (fetchStatus !== "idle") this.#started.set(query.queryHash, ++this.#order);
    }
    cache.subscribe((event) => this.#hear(event));
  }

  refused(item: string): boolean {
    return this.#refused.has(item);
  }

  askRefused(id: string): boolean {
    return this.#refused.has(`ask:${id}`);
  }

  withdraw(item: string): void {
    if (this.#refused.has(item)) this.#withdrawn.add(item);
  }

  withdrawn(item: string): boolean {
    return this.#withdrawn.has(item);
  }

  leave(item: string): void {
    this.#left.add(item);
  }

  readonly subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => {
      this.#listeners.delete(listener);
    };
  };

  readonly version = (): number => this.#version;

  #hear(event: QueryCacheNotifyEvent): void {
    if (event.type !== "updated") return;
    const { action, query } = event;
    const item = itemOfRead(query.queryKey);
    if (item === undefined) return;
    if (action.type === "fetch") {
      this.#started.set(query.queryHash, ++this.#order);
      return;
    }
    if (action.type === "error" || action.type === "failed") {
      if (isMissingOrForbidden(action.error)) {
        this.#refused.set(item, ++this.#order);
        if (this.#left.delete(item)) this.#withdrawn.add(item);
        this.#tell();
      } else if (action.type === "error") this.#left.delete(item);
      if (action.type === "failed") this.#started.set(query.queryHash, ++this.#order);
      return;
    }
    if (action.type === "setState" && query.state.fetchStatus === "idle") {
      this.#left.delete(item);
      return;
    }
    if (action.type !== "success" || action.manual === true) return;
    const [kind, id] = query.queryKey;
    if (
      kind === ASK_LOOKUP_KEY &&
      action.data === this.#client.getQueryData([ASK_THREAD_KEY, id])
    ) {
      return;
    }
    this.#left.delete(item);
    const refusal = this.#refused.get(item);
    if (refusal === undefined || refusal > (this.#started.get(query.queryHash) ?? 0)) return;
    this.#refused.delete(item);
    this.#withdrawn.delete(item);
    this.#tell();
  }

  #tell(): void {
    this.#version += 1;
    for (const listener of this.#listeners) listener();
  }
}

const refusalsOf = new WeakMap<QueryClient, ItemRefusals>();

export function keepItemRefusals(client: QueryClient): ItemRefusals {
  const kept = refusalsOf.get(client);
  if (kept !== undefined) return kept;
  const refusals = new ItemRefusals(client);
  refusalsOf.set(client, refusals);
  return refusals;
}
