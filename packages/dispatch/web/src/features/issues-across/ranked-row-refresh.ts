import type { IssueSummary } from "@legion/contracts";
import { QueryObserver, useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useRef } from "react";
import { api } from "../../api/client";
import { issuesAcrossRowsKey } from "../../api/issue-query";
import { readOut } from "../../api/query-client";
import { ownQuery, refreshQueries } from "../../api/query-refresh";
import { sameRead } from "../../api/read-purpose";
import type { IssuesAcrossListKey } from "./issues-across-model";
import { lostListAccess } from "./useListMoves";

export function useRankedRowRefreshes(
  listKey: IssuesAcrossListKey,
  rows: readonly IssueSummary[],
  accessEpoch: { readonly current: number },
  isViewer: () => boolean,
  waitForMoves: () => Promise<void> | undefined
): void {
  const client = useQueryClient();
  const readers = useRef(new Map<string, () => void>());
  useLayoutEffect(() => {
    const active = readers.current;
    return () => {
      for (const stop of active.values()) stop();
      active.clear();
    };
  }, []);
  useLayoutEffect(() => {
    const active = readers.current;
    const present = new Set(rows.map(({ key }) => key));
    for (const [key, stop] of active) {
      if (present.has(key)) continue;
      stop();
      active.delete(key);
    }
    for (const key of present) {
      if (active.has(key)) continue;
      const queryKey = [...issuesAcrossRowsKey, key, listKey[1]] as const;
      const observer = new QueryObserver(client, {
        queryKey,
        enabled: false,
        retry: false,
        meta: { namedRefreshOnly: true },
        queryFn: async ({ signal }) => {
          const read = sameRead();
          const epoch = accessEpoch.current;
          const moving = waitForMoves();
          if (moving !== undefined) await moving;
          const fullRead = readOut(client, listKey);
          if (fullRead !== undefined) await fullRead.catch(() => undefined);
          if (signal.aborted || epoch !== accessEpoch.current || !isViewer()) return null;
          const current = client.getQueryData(listKey);
          if (!current?.pages.some(({ items }) => items.some((row) => row.key === key))) {
            return null;
          }
          const discard = [{ queryKey: listKey, exact: true, discardData: true }] as const;
          let updated: IssueSummary | undefined;
          try {
            const answer = await read(() =>
              api.get("/api/v2/issues", {}, { key: [key], limit: 1, open: true }, { signal })
            );
            updated = answer.items?.find((row) => row.key === key);
          } catch (cause) {
            if (!lostListAccess(cause)) throw cause;
          }
          const overlappingRead = updated === undefined ? undefined : readOut(client, listKey);
          if (overlappingRead !== undefined) await overlappingRead.catch(() => undefined);
          if (signal.aborted || epoch !== accessEpoch.current || !isViewer()) return null;
          if (updated === undefined) {
            refreshQueries(client, discard);
          } else {
            client.setQueryData(listKey, (data) => {
              if (data === undefined) return undefined;
              const pages = data.pages.map((page) => {
                const index = page.items.findIndex(
                  (row) => row.key === key && row.last_seq <= updated.last_seq
                );
                if (index < 0) return page;
                const items = page.items.slice();
                items[index] = updated;
                return { ...page, items };
              });
              return { ...data, pages };
            });
          }
          return null;
        },
      });
      const unsubscribe = observer.subscribe(() => undefined);
      const reader = ownQuery(client, queryKey, () => reader.read());
      active.set(key, () => {
        reader.stop();
        unsubscribe();
        client.removeQueries({ exact: true, queryKey });
      });
    }
  }, [accessEpoch, client, isViewer, listKey, rows, waitForMoves]);
}
