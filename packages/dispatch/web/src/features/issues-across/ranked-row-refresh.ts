import type { IssueSummary } from "@legion/contracts";
import { focusManager, QueryObserver, useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useRef } from "react";
import { pageShown } from "../../api/background-budget";
import { api } from "../../api/client";
import { issuesAcrossRowsKey } from "../../api/issue-query";
import { readOut } from "../../api/query-client";
import { ownQuery, refreshQueries, watchUnmatchedRefreshes } from "../../api/query-refresh";
import { sameRead } from "../../api/read-purpose";
import type { IssuesAcrossListKey } from "./issues-across-model";
import { lostListAccess } from "./useListMoves";

export function useRankedRowRefreshes(
  listKey: IssuesAcrossListKey,
  rows: readonly IssueSummary[],
  listReading: boolean,
  accessEpoch: { readonly current: number },
  isViewer: () => boolean,
  waitForMoves: () => Promise<void> | undefined
): void {
  const client = useQueryClient();
  const readers = useRef(new Map<string, { read: () => void; stop: () => void }>());
  const pending = useRef(new Set<string>());
  useLayoutEffect(
    () =>
      watchUnmatchedRefreshes(client, ({ queryKey }) => {
        const [kind, key] = queryKey;
        if (kind !== issuesAcrossRowsKey[0] || typeof key !== "string") return;
        const list = client.getQueryState(listKey);
        if (list === undefined) return;
        if (
          list.fetchStatus !== "idle" ||
          list.data?.pages.some(({ items }) => items.some((row) => row.key === key))
        ) {
          pending.current.add(key);
        }
      }),
    [client, listKey]
  );
  useLayoutEffect(() => {
    const active = readers.current;
    return () => {
      for (const reader of active.values()) reader.stop();
      active.clear();
    };
  }, []);
  useLayoutEffect(() => {
    const active = readers.current;
    const present = new Set(rows.map(({ key }) => key));
    for (const [key, reader] of active) {
      if (present.has(key)) continue;
      reader.stop();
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
          while (!focusManager.isFocused()) await pageShown(signal);
          if (signal.aborted || epoch !== accessEpoch.current || !isViewer()) return null;
          const current = client.getQueryState(listKey);
          const before = current?.data?.pages
            .flatMap(({ items }) => items)
            .find((row) => row.key === key);
          if (current === undefined || before === undefined) return null;
          let updated: IssueSummary | undefined;
          try {
            const answer = await read(() =>
              api.get("/api/v2/issues", {}, { key: [key], limit: 1, open: true }, { signal })
            );
            updated = answer.items?.find((row) => row.key === key);
          } catch (cause) {
            if (!lostListAccess(cause)) throw cause;
            if (!signal.aborted && epoch === accessEpoch.current && isViewer()) {
              refreshQueries(client, [{ queryKey: listKey, exact: true, discardData: true }]);
            }
            return null;
          }
          if (
            updated === undefined ||
            signal.aborted ||
            epoch !== accessEpoch.current ||
            !isViewer() ||
            client.getQueryState(listKey)?.dataUpdatedAt !== current.dataUpdatedAt
          )
            return null;
          client.setQueryData(
            listKey,
            (data) => {
              if (data === undefined || updated.last_seq < before.last_seq) return undefined;
              const pages = data.pages.map((page) => {
                const index = page.items.indexOf(before);
                if (index < 0) return page;
                const items = page.items.slice();
                items[index] = updated;
                return { ...page, items };
              });
              return pages.some((page, index) => page !== data.pages[index])
                ? { ...data, pages }
                : undefined;
            },
            { updatedAt: current.dataUpdatedAt }
          );
          return null;
        },
      });
      const unsubscribe = observer.subscribe(() => undefined);
      const reader = ownQuery(client, queryKey, () => reader.read());
      active.set(key, {
        read: reader.read,
        stop: () => {
          reader.stop();
          unsubscribe();
          client.removeQueries({ exact: true, queryKey });
        },
      });
    }
    for (const key of pending.current) {
      const reader = active.get(key);
      if (reader !== undefined) {
        pending.current.delete(key);
        reader.read();
      }
    }
    if (!listReading) pending.current.clear();
  }, [accessEpoch, client, isViewer, listKey, listReading, rows, waitForMoves]);
}
