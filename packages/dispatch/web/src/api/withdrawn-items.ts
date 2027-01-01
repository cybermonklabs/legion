import {
  hashKey,
  QueriesObserver,
  type QueryCacheNotifyEvent,
  type QueryClient,
  type QueryFunctionContext,
  type QueryKey,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";

import { isMissingOrForbidden } from "./client";

export interface ItemQuery {
  readonly queryKey: QueryKey;
  queryFn?(context: QueryFunctionContext): unknown;
}

interface HeldRead {
  readonly hash: string;
  readonly id: string;
  readonly query: ItemQuery;
}

const NONE: ReadonlySet<string> = new Set();

class ItemAnswers {
  #order = 0;
  #idsOf = new Map<string, ReadonlySet<string>>();
  #hashOf = new Map<string, string>();
  readonly #started = new Map<string, number>();
  readonly #refused = new Map<string, number>();
  #shown: ReadonlySet<string> = NONE;
  #show: ((refused: ReadonlySet<string>) => void) | undefined;

  listen(client: QueryClient, show: (refused: ReadonlySet<string>) => void): () => void {
    this.#show = show;
    if (this.#shown.size > 0) show(this.#shown);
    const stop = client.getQueryCache().subscribe((event) => this.#hear(event));
    return () => {
      stop();
      this.#show = undefined;
    };
  }

  hold(client: QueryClient, held: readonly HeldRead[]): void {
    const cache = client.getQueryCache();
    const idsOf = new Map<string, Set<string>>();
    const hashOf = new Map<string, string>();
    for (const { hash, id } of held) {
      if (hashOf.has(id)) continue;
      hashOf.set(id, hash);
      idsOf.set(hash, (idsOf.get(hash) ?? new Set<string>()).add(id));
      if (this.#hashOf.get(id) === hash) continue;
      const state = cache.get(hash)?.state;
      if (state?.status !== "error" || !isMissingOrForbidden(state.error)) continue;
      this.#refused.set(id, ++this.#order);
      if (state.fetchStatus !== "idle") this.#started.set(hash, ++this.#order);
    }
    for (const id of this.#refused.keys()) {
      if (!hashOf.has(id)) this.#refused.delete(id);
    }
    for (const hash of this.#started.keys()) {
      if (!idsOf.has(hash)) this.#started.delete(hash);
    }
    this.#idsOf = idsOf;
    this.#hashOf = hashOf;
    if ([...this.#refused.keys()].some((id) => !this.#shown.has(id))) this.#publish();
    else this.#shown = new Set(this.#refused.keys());
  }

  holds(id: string): boolean {
    return this.#hashOf.has(id);
  }

  #hear(event: QueryCacheNotifyEvent): void {
    if (event.type !== "updated") return;
    const { action, query } = event;
    const ids = this.#idsOf.get(query.queryHash);
    if (ids === undefined) return;
    if (action.type === "fetch") {
      this.#started.set(query.queryHash, ++this.#order);
      return;
    }
    if (action.type === "error" && isMissingOrForbidden(action.error)) {
      const refusal = ++this.#order;
      for (const id of ids) this.#refused.set(id, refusal);
      this.#publish();
      return;
    }
    if (action.type !== "success" || action.manual === true) return;
    const started = this.#started.get(query.queryHash) ?? 0;
    for (const id of ids) {
      const refusal = this.#refused.get(id);
      if (refusal !== undefined && refusal < started) this.#refused.delete(id);
    }
    this.#publish();
  }

  #publish(): void {
    const shown = this.#shown;
    if (
      shown.size === this.#refused.size &&
      [...this.#refused.keys()].every((id) => shown.has(id))
    ) {
      return;
    }
    this.#shown = new Set(this.#refused.keys());
    this.#show?.(this.#shown);
  }
}

export interface WithdrawnItems<Row> {
  readonly hold: (rows: readonly Row[]) => void;
  readonly withdrawn: (id: string) => boolean;
}

export function useWithdrawnItems<Row>({
  idOf,
  itemQuery,
}: {
  readonly idOf: (row: Row) => string;
  readonly itemQuery: (row: Row) => ItemQuery | undefined;
}): WithdrawnItems<Row> {
  const client = useQueryClient();
  const [answers] = useState(() => new ItemAnswers());
  const [reads] = useState(() => new QueriesObserver(client, []));
  const [subscribe] = useState(() => (changed: () => void) => reads.subscribe(changed));
  const [refused, setRefused] = useState(NONE);
  const heldReads = useRef<readonly ItemQuery[] | undefined>(undefined);
  useLayoutEffect(() => answers.listen(client, setRefused), [answers, client]);
  useSyncExternalStore(subscribe, () => reads.getCurrentResult());
  useEffect(() => {
    const queries = heldReads.current;
    if (queries === undefined) return;
    heldReads.current = undefined;
    reads.setQueries(queries.map((query) => ({ ...query, refetchOnMount: "always" as const })));
  });
  return {
    hold: (rows) => {
      const held: HeldRead[] = rows.flatMap((row) => {
        const query = itemQuery(row);
        return query === undefined ? [] : [{ hash: hashKey(query.queryKey), id: idOf(row), query }];
      });
      answers.hold(client, held);
      heldReads.current = [...new Map(held.map(({ hash, query }) => [hash, query])).values()];
    },
    withdrawn: (id) => refused.has(id) && answers.holds(id),
  };
}
