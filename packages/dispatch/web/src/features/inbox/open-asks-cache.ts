/**
 * The optimistic writes over the reads of the open asks (`openAsksKey`): every project's read the
 * Inbox, the margin, the Agents page and the Machines page share, and each project's own. Every
 * write that moves an open ask on the press - a hand-on, a snooze, an answer or a decline -
 * moves it in each of them as well as in the one read (`one-read-cache.ts`), puts it back
 * where the server refuses the write, and reads them again once the server has decided it. The
 * helpers over both at once (`inboxAsksKeys`, `cancelInboxAsks`, `inboxAsksSnapshot`,
 * `patchInboxAsks`, `restoreInboxAsks`) take each step in the order every such write takes it.
 *
 * Nothing here is a hook, so the writes call it from their own callbacks.
 */

import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { meInboxQuery, openAsksKey } from "../../api/queries";
import type { InboxRow } from "../../api/types";
import {
  cancelMeInbox,
  type MeInboxSnapshot,
  meInboxSnapshot,
  patchMeInboxAsks,
  restoreMeInboxAsk,
} from "./one-read-cache";

/** Every cached read of the open asks as it stood before a write moved it, for the rollback. */
export type OpenAsksSnapshot = readonly (readonly [QueryKey, InboxRow[] | undefined])[];

/** The key of every read of the open asks the cache holds now, which a write's hold names one by
 *  one (`holdBackReads` holds exact keys). */
export function openAsksKeys(queryClient: QueryClient): QueryKey[] {
  return queryClient
    .getQueryCache()
    .findAll({ queryKey: openAsksKey })
    .map((query) => query.queryKey);
}

/** Every cached read of the open asks, for a write to put back. */
export function openAsksSnapshot(queryClient: QueryClient): OpenAsksSnapshot {
  return queryClient.getQueriesData<InboxRow[]>({ queryKey: openAsksKey });
}

/** Cancels every read of the open asks in flight, so none lands over the optimistic write. */
export function cancelOpenAsks(queryClient: QueryClient): Promise<void> {
  return queryClient.cancelQueries({ queryKey: openAsksKey });
}

/** Leaves each row of every cached read of the open asks as `edit` leaves it: the row it returns,
 *  or none where it returns undefined. */
export function patchOpenAsks(
  queryClient: QueryClient,
  edit: (row: InboxRow) => InboxRow | undefined
): void {
  queryClient.setQueriesData<InboxRow[]>({ queryKey: openAsksKey }, (current) =>
    current?.flatMap((row) => {
      const next = edit(row);
      return next === undefined ? [] : [next];
    })
  );
}

/** Puts the row of `ask` back in each read of the open asks `snapshot` held it in, as it stood
 *  there: over the row standing now, or - where the write took it out - before the first row that
 *  stood after it then and stands still, else at the end. Every other row stays as it is now. A
 *  read `snapshot` held no row of `ask` in is one the write did not change, and stays too. */
function restoreOpenAsk(queryClient: QueryClient, snapshot: OpenAsksSnapshot, ask: string): void {
  for (const [key, before] of snapshot) {
    const saved = before?.find((row) => row.id === ask);
    const current = queryClient.getQueryData<InboxRow[]>(key);
    if (before === undefined || saved === undefined || current === undefined) continue;
    if (current.includes(saved)) continue;
    if (current.some((row) => row.id === ask)) {
      queryClient.setQueryData<InboxRow[]>(
        key,
        current.map((row) => (row.id === ask ? saved : row))
      );
      continue;
    }
    const after = new Set(before.slice(before.indexOf(saved) + 1).map((row) => row.id));
    const next = current.findIndex((row) => after.has(row.id));
    const rows = [...current];
    rows.splice(next === -1 ? rows.length : next, 0, saved);
    queryClient.setQueryData<InboxRow[]>(key, rows);
  }
}

/** Reads every read of the open asks again. */
export function invalidateOpenAsks(queryClient: QueryClient): Promise<void> {
  return queryClient.invalidateQueries({ queryKey: openAsksKey });
}

/** Every cached read an Inbox ask row is drawn from as it stood before a write moved the row of
 *  `ask`, the one ask the write moves: the reads of the open asks and those of the one read, for
 *  the rollback, which puts back that row alone (`restoreInboxAsks`). */
export interface InboxAsksSnapshot {
  readonly ask: string;
  readonly openAsks: OpenAsksSnapshot;
  readonly oneRead: MeInboxSnapshot;
}

/** The key of every read an Inbox ask row is drawn from: each read of the open asks the cache holds
 *  now, then the one read's Inbox answer, which a write's hold names one by one. */
export function inboxAsksKeys(queryClient: QueryClient): QueryKey[] {
  return [...openAsksKeys(queryClient), meInboxQuery().queryKey];
}

/** Cancels every read of the open asks and of the one read in flight, so none lands over the
 *  optimistic write. */
export function cancelInboxAsks(queryClient: QueryClient): Promise<unknown> {
  return Promise.all([cancelOpenAsks(queryClient), cancelMeInbox(queryClient)]);
}

/** Every cached read of the open asks, then every cached read of the one read, before a write
 *  moves the row of `ask`, for the rollback (`restoreInboxAsks`). */
export function inboxAsksSnapshot(queryClient: QueryClient, ask: string): InboxAsksSnapshot {
  const openAsks = openAsksSnapshot(queryClient);
  return { ask, openAsks, oneRead: meInboxSnapshot(queryClient) };
}

/** Leaves each ask row of the open asks' reads, then of the one read's, as `edit` leaves it; each
 *  row of `joined` joins the reader's own Inbox answer where it holds none (`patchMeInboxAsks`). */
export function patchInboxAsks(
  queryClient: QueryClient,
  edit: (row: InboxRow) => InboxRow | undefined,
  joined?: readonly InboxRow[]
): void {
  patchOpenAsks(queryClient, edit);
  patchMeInboxAsks(queryClient, edit, joined);
}

/** Puts the row of the ask `snapshot` names back as it stood in each read `snapshot` holds: the
 *  open asks' reads (`restoreOpenAsk`), then the one read's (`restoreMeInboxAsk`). Every other row,
 *  entry, page and count stays as it is now, so a write made while this one was out keeps what it
 *  did. */
export function restoreInboxAsks(
  queryClient: QueryClient,
  snapshot: InboxAsksSnapshot | undefined
): void {
  if (snapshot === undefined) return;
  restoreOpenAsk(queryClient, snapshot.openAsks, snapshot.ask);
  restoreMeInboxAsk(queryClient, snapshot.oneRead, snapshot.ask);
}
