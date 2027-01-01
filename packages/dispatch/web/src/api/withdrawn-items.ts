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
}: {
  readonly idOf: (row: Row) => string;
  readonly itemQuery: (row: Row) => ItemQuery | undefined;
}): WithdrawnItems<Row> {
  const client = useQueryClient();
  const refusals = keepItemRefusals(client);
  const [reads] = useState(() => new QueriesObserver(client, []));
  const [subscribe] = useState(() => (changed: () => void) => reads.subscribe(changed));
  const [itemOf] = useState(() => new Map<string, string>());
  const heldReads = useRef<readonly ItemQuery[] | undefined>(undefined);
  const [, redraw] = useReducer((count: number) => count + 1, 0);
  useSyncExternalStore(refusals.subscribe, refusals.version);
  useSyncExternalStore(subscribe, () => reads.getCurrentResult());
  useEffect(() => {
    const queries = heldReads.current;
    if (queries === undefined) return;
    heldReads.current = undefined;
    reads.setQueries(queries.map((query) => ({ ...query, refetchOnMount: "always" as const })));
  });
  return {
    hold: (rows) => {
      const queries = new Map<string, ItemQuery>();
      let newlyRefused = false;
      for (const row of rows) {
        const query = itemQuery(row);
        const item = query === undefined ? undefined : itemOfRead(query.queryKey);
        if (query === undefined || item === undefined) continue;
        const id = idOf(row);
        if (itemOf.get(id) !== item && refusals.refused(item)) newlyRefused = true;
        itemOf.set(id, item);
        queries.set(hashKey(query.queryKey), query);
      }
      heldReads.current = [...queries.values()];
      if (newlyRefused) redraw();
    },
    withdrawn: (id) => {
      const item = itemOf.get(id);
      return item !== undefined && refusals.refused(item);
    },
  };
}
