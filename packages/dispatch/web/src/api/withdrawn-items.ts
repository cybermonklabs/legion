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

export function useWithdrawnItems<Row>({
  idOf,
  itemQuery,
  listed,
}: {
  readonly idOf: (row: Row) => string;
  readonly itemQuery: (row: Row) => ItemQuery | undefined;
  readonly listed: (id: string) => Row | undefined;
}): WithdrawnItems<Row> {
  const client = useQueryClient();
  const refusals = keepItemRefusals(client);
  const [reads] = useState(() => new QueriesObserver(client, []));
  const [subscribe] = useState(() => (changed: () => void) => reads.subscribe(changed));
  const held = useRef<ReadonlyMap<string, Row>>(new Map());
  const heldReads = useRef<readonly ItemQuery[] | undefined>(undefined);
  const heldNow = useRef<readonly ItemQuery[]>([]);
  const [, redraw] = useReducer((count: number) => count + 1, 0);
  useSyncExternalStore(refusals.subscribe, refusals.version);
  useSyncExternalStore(subscribe, () => reads.getCurrentResult());
  useEffect(() => {
    const queries = heldReads.current;
    if (queries === undefined) return;
    heldReads.current = undefined;
    reads.setQueries(queries.map((query) => ({ ...query, refetchOnMount: "always" as const })));
  });
  useEffect(
    () => () => {
      for (const { queryKey } of heldNow.current) {
        const item = itemOfRead(queryKey);
        const read = client.getQueryState(queryKey);
        if (item !== undefined && read !== undefined && read.fetchStatus !== "idle") {
          refusals.leave(item);
        }
      }
    },
    [client, refusals]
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
    withdrawn: (id) => {
      const kept = itemOf(held.current.get(id));
      if (kept !== undefined && refusals.refused(kept)) {
        refusals.withdraw(kept);
        return true;
      }
      const item = itemOf(listed(id));
      return item !== undefined && refusals.withdrawn(item);
    },
  };
}
