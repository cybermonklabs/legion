import {
  type QueryCacheNotifyEvent,
  type QueryClient,
  useQueryClient,
} from "@tanstack/react-query";
import { createContext, useCallback, useContext, useSyncExternalStore } from "react";

import { isMissingOrForbidden } from "../../api/client";
import { askThreadQuery } from "../../api/queries";
import type { Ask, AskRead } from "../../api/types";
import { THREAD_UNREAD_REFUSAL } from "../conversation/composer-words";

interface ListedCopy {
  readonly listedAt: number;
  readonly version: string;
}

interface Copies {
  readonly landings: Map<string, number>;
  readonly listeners: Set<() => void>;
  readonly pending: Map<string, ListedCopy>;
}

const ASK_READ = askThreadQuery("").queryKey[0];

const copiesOf = new WeakMap<QueryClient, Copies>();

export const HeldAskContext = createContext<string | undefined>(undefined);

export function askVersion(
  ask: Pick<
    Ask,
    "answer" | "edited_at" | "multiple" | "options" | "question" | "revision" | "state"
  >
): string {
  return JSON.stringify([
    ask.state,
    ask.edited_at ?? null,
    ask.revision ?? null,
    ask.answer?.at ?? null,
    ask.question,
    (ask.options ?? []).map((option) => option.label),
    ask.multiple ?? false,
  ]);
}

function land(copies: Copies, id: string, read: AskRead | undefined): void {
  const copy = copies.pending.get(id);
  if (copy === undefined) return;
  copies.pending.delete(id);
  if (read !== undefined && askVersion(read.ask) !== copy.version) {
    copies.landings.set(id, (copies.landings.get(id) ?? 0) + 1);
  }
  for (const listener of copies.listeners) listener();
}

function copiesIn(client: QueryClient): Copies {
  const known = copiesOf.get(client);
  if (known !== undefined) return known;
  const copies: Copies = { landings: new Map(), listeners: new Set(), pending: new Map() };
  copiesOf.set(client, copies);
  client.getQueryCache().subscribe((event: QueryCacheNotifyEvent) => {
    const [kind, id] = event.query.queryKey;
    if (kind !== ASK_READ || typeof id !== "string" || !copies.pending.has(id)) return;
    if (event.type === "removed") {
      land(copies, id, undefined);
      return;
    }
    if (event.type !== "updated") return;
    const { action } = event;
    if (action.type === "success" && action.manual !== true) {
      land(copies, id, event.query.state.data as AskRead | undefined);
    } else if (action.type === "error" && isMissingOrForbidden(action.error)) {
      land(copies, id, undefined);
      event.query.setState({ data: undefined, dataUpdatedAt: 0 });
    }
  });
  return copies;
}

export function offerAskRead(client: QueryClient, read: AskRead, listedAt?: number): void {
  const copies = copiesIn(client);
  const id = read.ask.id;
  const { queryKey } = askThreadQuery(id);
  const copy = copies.pending.get(id);
  const shown = client.getQueryData(queryKey) !== undefined;
  if (listedAt === undefined) {
    if (shown && copy === undefined) return;
    client.setQueryData(queryKey, read);
    land(copies, id, read);
    return;
  }
  if (shown && (copy === undefined || copy.listedAt > listedAt)) return;
  copies.pending.set(id, { listedAt, version: askVersion(read.ask) });
  client.setQueryData(queryKey, read, { updatedAt: 0 });
  void client.invalidateQueries(
    { exact: true, queryKey, refetchType: "active" },
    { cancelRefetch: false }
  );
  for (const listener of copies.listeners) listener();
}

export function askReadPending(client: QueryClient, askId: string | undefined): boolean {
  return askId !== undefined && copiesOf.get(client)?.pending.has(askId) === true;
}

export function useCardReadPending(): () => boolean {
  const client = useQueryClient();
  const askId = useContext(HeldAskContext);
  return useCallback(() => askReadPending(client, askId), [askId, client]);
}

function useCopies<T>(client: QueryClient, read: (copies: Copies | undefined) => T): T {
  const subscribe = useCallback(
    (listener: () => void) => {
      const { listeners } = copiesIn(client);
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    [client]
  );
  const now = () => read(copiesOf.get(client));
  return useSyncExternalStore(subscribe, now, now);
}

export function useAskReadLanding(client: QueryClient, askId: string): number {
  return useCopies(client, (copies) => copies?.landings.get(askId) ?? 0);
}

export function useReadWait(askId: string): string | null {
  const client = useQueryClient();
  return useCopies(client, (copies) =>
    copies?.pending.has(askId) === true ? THREAD_UNREAD_REFUSAL : null
  );
}
