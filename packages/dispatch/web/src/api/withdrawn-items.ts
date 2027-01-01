import {
  hashKey,
  type QueryCacheNotifyEvent,
  type QueryClient,
  type QueryFunctionContext,
  type QueryKey,
  useQueries,
  useQueryClient,
} from "@tanstack/react-query";
import { useLayoutEffect, useMemo, useState } from "react";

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
    this.#publish();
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

export function useWithdrawnItems<Row>({
  idOf,
  itemQuery,
  reads,
}: {
  readonly idOf: (row: Row) => string;
  readonly itemQuery: (row: Row) => ItemQuery | undefined;
  readonly reads: readonly Row[];
}): (id: string) => boolean {
  const client = useQueryClient();
  const [answers] = useState(() => new ItemAnswers());
  const [refused, setRefused] = useState(NONE);
  const held: HeldRead[] = reads.flatMap((row) => {
    const query = itemQuery(row);
    return query === undefined ? [] : [{ hash: hashKey(query.queryKey), id: idOf(row), query }];
  });
  useLayoutEffect(() => answers.listen(client, setRefused), [answers, client]);
  useLayoutEffect(() => {
    answers.hold(client, held);
  });
  const results = useQueries({
    queries: held.map(({ query }) => ({ ...query, refetchOnMount: "always" as const })),
  });
  const withdrawn = JSON.stringify(
    [
      ...new Set(
        held
          .filter(({ id }, index) => {
            const result = results[index];
            return (
              refused.has(id) || (result?.status === "error" && isMissingOrForbidden(result.error))
            );
          })
          .map(({ id }) => id)
      ),
    ].sort()
  );
  return useMemo(() => {
    const ids = new Set<string>(JSON.parse(withdrawn));
    return (id: string) => ids.has(id);
  }, [withdrawn]);
}
