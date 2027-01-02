import {
  hashKey,
  QueriesObserver,
  type QueryFunctionContext,
  type QueryKey,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useReducer, useRef, useState, useSyncExternalStore } from "react";

import { itemOfRead, keepItemRefusals } from "./item-refusals";

export interface ItemQuery {
  readonly queryKey: QueryKey;
  queryFn?(context: QueryFunctionContext): unknown;
}

export interface WithdrawnItems<Row> {
  readonly hold: (rows: readonly Row[]) => void;
  readonly withdrawn: (id: string) => boolean;
}

/** The rows a page still holds after they left its data, each read by its own item, and
 *  withdrawn while that read is refused (403 or 404). Nothing is kept across mounts. When a
 *  held row's item is refused, the page's own list reads are cancelled and then asked for again,
 *  so no list answer from before the refusal lands after it, also where a list has no answer yet
 *  and a read would otherwise join the one that is out. When the page goes while the read of a
 *  held row is out, its list reads are cancelled and marked old with no read, so the next mount
 *  reads them again. `lists` are the keys, or key prefixes, of the reads the page's rows come
 *  from. */
export function useWithdrawnItems<Row>({
  idOf,
  itemQuery,
  lists,
}: {
  readonly idOf: (row: Row) => string;
  readonly itemQuery: (row: Row) => ItemQuery | undefined;
  readonly lists: readonly QueryKey[];
}): WithdrawnItems<Row> {
  const client = useQueryClient();
  const refusals = keepItemRefusals(client);
  const [reads] = useState(() => new QueriesObserver(client, []));
  const [subscribe] = useState(() => (changed: () => void) => reads.subscribe(changed));
  const held = useRef<ReadonlyMap<string, Row>>(new Map());
  const heldReads = useRef<readonly ItemQuery[] | undefined>(undefined);
  const heldNow = useRef<readonly ItemQuery[]>([]);
  const listsNow = useRef(lists);
  listsNow.current = lists;
  const [asked] = useState(() => new Set<string>());
  const [toAsk] = useState(() => new Set<string>());
  const [, redraw] = useReducer((count: number) => count + 1, 0);
  useSyncExternalStore(refusals.subscribe, refusals.version);
  useSyncExternalStore(subscribe, () => reads.getCurrentResult());
  for (const { queryKey } of heldNow.current) {
    const item = itemOfRead(queryKey);
    if (item !== undefined && refusals.refused(item) && !asked.has(item)) toAsk.add(item);
  }
  useEffect(() => {
    const queries = heldReads.current;
    if (queries !== undefined) {
      heldReads.current = undefined;
      reads.setQueries(queries.map((query) => ({ ...query, refetchOnMount: "always" as const })));
    }
    for (const item of asked) if (!refusals.refused(item)) asked.delete(item);
    if (toAsk.size === 0) return;
    for (const item of toAsk) asked.add(item);
    toAsk.clear();
    const lists = listsNow.current;
    for (const queryKey of lists) void client.cancelQueries({ queryKey });
    for (const queryKey of lists) void client.invalidateQueries({ queryKey });
  });
  useEffect(
    () => () => {
      const out = heldNow.current.some(
        ({ queryKey }) => (client.getQueryState(queryKey)?.fetchStatus ?? "idle") !== "idle"
      );
      if (!out) return;
      for (const queryKey of listsNow.current) {
        void client.cancelQueries({ queryKey });
        void client.invalidateQueries({ queryKey, refetchType: "none" });
      }
    },
    [client]
  );
  const itemOf = (row: Row | undefined): string | undefined => {
    const query = row === undefined ? undefined : itemQuery(row);
    return query === undefined ? undefined : itemOfRead(query.queryKey);
  };
  const refused = (row: Row | undefined): boolean => {
    const item = itemOf(row);
    return item !== undefined && refusals.refused(item);
  };
  return {
    hold: (rows) => {
      const before = held.current;
      const now = new Map<string, Row>();
      const queries = new Map<string, ItemQuery>();
      for (const row of rows) {
        const query = itemQuery(row);
        if (query === undefined) continue;
        now.set(idOf(row), row);
        queries.set(hashKey(query.queryKey), query);
      }
      held.current = now;
      heldReads.current = [...queries.values()];
      heldNow.current = heldReads.current;
      if ([...now].some(([id, row]) => !before.has(id) && refused(row))) redraw();
    },
    withdrawn: (id) => refused(held.current.get(id)),
  };
}
