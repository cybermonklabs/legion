import type { IssueSummary } from "@legion/contracts";
import { focusManager, QueryObserver, useQueryClient } from "@tanstack/react-query";
import { useCallback, useLayoutEffect, useRef } from "react";
import { pageShown } from "../../api/background-budget";
import { api } from "../../api/client";
import { issuesAcrossRowsKey } from "../../api/issue-query";
import { readOut } from "../../api/query-client";
import { ownQuery, refreshQueries, watchUnmatchedRefreshes } from "../../api/query-refresh";
import { backgroundRead, readingAs, sameRead } from "../../api/read-purpose";
import type { IssuesAcrossListKey } from "./issues-across-model";
import { lostListAccess } from "./useListMoves";

export function useRankedRowRefreshes(
  listKey: IssuesAcrossListKey,
  rows: readonly IssueSummary[],
  listReading: boolean,
  accessEpoch: { readonly current: number },
  isViewer: () => boolean,
  waitForMoves: () => Promise<void> | undefined,
  rowGone: (key: string) => void,
  rowReadRefused: () => void
): void {
  const client = useQueryClient();
  const readers = useRef(new Map<string, { read: () => void; stop: () => void }>());
  const pending = useRef(new Set<string>());
  const life = useRef<AbortController | undefined>(undefined);
  const flushing = useRef(false);
  const heldBack = useCallback((): (() => Promise<unknown>) | undefined => {
    const reading = waitForMoves() ?? readOut(client, listKey)?.catch(() => undefined);
    if (reading !== undefined) return () => reading;
    return focusManager.isFocused() ? undefined : () => pageShown(life.current?.signal);
  }, [client, listKey, waitForMoves]);
  const flush = useCallback(async () => {
    if (flushing.current) return;
    flushing.current = true;
    try {
      for (let held = heldBack(); held !== undefined; held = heldBack()) await held();
    } catch {
      return;
    } finally {
      flushing.current = false;
    }
    for (const key of pending.current) {
      const reader = readers.current.get(key);
      if (reader === undefined) continue;
      pending.current.delete(key);
      readingAs(backgroundRead(), reader.read);
    }
  }, [heldBack]);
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
    const lifetime = new AbortController();
    life.current = lifetime;
    return () => {
      lifetime.abort();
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
          if (heldBack() !== undefined) {
            pending.current.add(key);
            void flush();
            return null;
          }
          if (signal.aborted || !isViewer()) return null;
          const before = client
            .getQueryData(listKey)
            ?.pages.flatMap(({ items }) => items)
            .find((row) => row.key === key);
          if (before === undefined) return null;
          let updated: IssueSummary | undefined;
          try {
            const answer = await read(() =>
              api.get("/api/v2/issues", {}, { key: [key], limit: 1, open: true }, { signal })
            );
            updated = answer.items?.find((row) => row.key === key);
          } catch (cause) {
            if (!lostListAccess(cause)) {
              if (!signal.aborted && epoch === accessEpoch.current && isViewer()) rowReadRefused();
              throw cause;
            }
            if (!signal.aborted && epoch === accessEpoch.current && isViewer()) {
              refreshQueries(client, [{ queryKey: listKey, exact: true, discardData: true }]);
            }
            return null;
          }
          const appending = readOut(client, listKey);
          if (appending !== undefined) await appending.catch(() => undefined);
          const current = client.getQueryState(listKey);
          if (
            current === undefined ||
            signal.aborted ||
            epoch !== accessEpoch.current ||
            !isViewer() ||
            current.data?.pages.flatMap(({ items }) => items).find((row) => row.key === key) !==
              before
          )
            return null;
          if (updated === undefined) {
            rowGone(key);
            return null;
          }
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
      const reader = ownQuery(client, queryKey, () => {
        pending.current.add(key);
        void flush();
      });
      active.set(key, {
        read: reader.read,
        stop: () => {
          reader.stop();
          unsubscribe();
          client.removeQueries({ exact: true, queryKey });
        },
      });
    }
    if (!listReading) {
      for (const key of pending.current) if (!active.has(key)) pending.current.delete(key);
    }
    if (pending.current.size > 0) void flush();
  }, [
    accessEpoch,
    client,
    flush,
    heldBack,
    isViewer,
    listKey,
    listReading,
    rowGone,
    rowReadRefused,
    rows,
  ]);
}
