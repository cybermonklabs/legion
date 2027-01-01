import {
  type QueryCacheNotifyEvent,
  type QueryClient,
  useQueryClient,
} from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useSyncExternalStore,
} from "react";

import { isMissingOrForbidden } from "../../api/client";
import { askThreadQuery } from "../../api/queries";
import type { Ask, AskRead } from "../../api/types";
import { useTooltips } from "../../components/tooltips";
import { pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import { useInHeldFoot } from "../ask-body/held-foot";
import { THREAD_UNREAD_REFUSAL } from "../conversation/composer-words";

interface ListedCopy {
  readonly listedAt: number;
  readonly version: string;
}

interface Refusal {
  readonly at: number;
  readonly error: unknown;
}

interface Copies {
  readonly landings: Map<string, number>;
  readonly listeners: Set<() => void>;
  readonly pending: Map<string, ListedCopy>;
  readonly pressed: Set<string>;
  readonly refusals: Map<string, Refusal>;
}

const ASK_READ = askThreadQuery("").queryKey[0];
const ASK_LOOKUP = "ask";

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
  copies.pressed.delete(id);
  if (read !== undefined && askVersion(read.ask) !== copy.version) {
    copies.landings.set(id, (copies.landings.get(id) ?? 0) + 1);
  }
  for (const listener of copies.listeners) listener();
}

function copiesIn(client: QueryClient): Copies {
  const known = copiesOf.get(client);
  if (known !== undefined) return known;
  const copies: Copies = {
    landings: new Map(),
    listeners: new Set(),
    pending: new Map(),
    pressed: new Set(),
    refusals: new Map(),
  };
  copiesOf.set(client, copies);
  client.getQueryCache().subscribe((event: QueryCacheNotifyEvent) => {
    const [kind, id] = event.query.queryKey;
    if ((kind !== ASK_READ && kind !== ASK_LOOKUP) || typeof id !== "string") return;
    const refusal =
      event.type === "updated" &&
      (event.action.type === "error" || event.action.type === "failed") &&
      isMissingOrForbidden(event.action.error)
        ? event.action.error
        : undefined;
    if (refusal !== undefined) {
      copies.refusals.set(id, { at: performance.now(), error: refusal });
      const lookup = client.getQueryCache().find({ exact: true, queryKey: [ASK_LOOKUP, id] });
      if (lookup !== undefined && lookup.state.data !== undefined) {
        lookup.setState({
          data: undefined,
          dataUpdatedAt: 0,
          error: refusal,
          errorUpdatedAt: Date.now(),
          status: "error",
        });
      }
    }
    if (kind !== ASK_READ || !copies.pending.has(id)) return;
    if (event.type === "removed") {
      land(copies, id, undefined);
      return;
    }
    if (event.type !== "updated") return;
    const { action } = event;
    if (action.type === "success" && action.manual !== true) {
      land(copies, id, event.query.state.data as AskRead | undefined);
    } else if (action.type === "error" && refusal !== undefined) {
      land(copies, id, undefined);
      event.query.setState({ data: undefined, dataUpdatedAt: 0 });
    }
  });
  return copies;
}

export function askReadsFrom(client: QueryClient): number {
  copiesIn(client);
  return performance.now();
}

export function askRefusalSince(client: QueryClient, id: string, from: number): unknown {
  const refusal = copiesIn(client).refusals.get(id);
  return refusal !== undefined && from <= refusal.at ? refusal.error : undefined;
}

export function askRefusedSince(client: QueryClient, id: string, from: number): boolean {
  return askRefusalSince(client, id, from) !== undefined;
}

export function offerAskRead(
  client: QueryClient,
  read: AskRead,
  from: number,
  source: "list" | "lookup"
): void {
  const copies = copiesIn(client);
  const id = read.ask.id;
  if (askRefusedSince(client, id, from)) return;
  const { queryKey } = askThreadQuery(id);
  const copy = copies.pending.get(id);
  const shown = client.getQueryData(queryKey) !== undefined;
  if (source === "lookup") {
    if (shown && copy === undefined) return;
    client.setQueryData(queryKey, read);
    land(copies, id, read);
    return;
  }
  if (shown && (copy === undefined || copy.listedAt > from)) return;
  copies.pending.set(id, { listedAt: from, version: askVersion(read.ask) });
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

export function askReadHeld(client: QueryClient, askId: string | undefined): boolean {
  const copies = copiesOf.get(client);
  if (askId === undefined || copies?.pending.has(askId) !== true) return false;
  if (!copies.pressed.has(askId)) {
    copies.pressed.add(askId);
    for (const listener of copies.listeners) listener();
  }
  return true;
}

export function useCardReadHold(): () => boolean {
  const client = useQueryClient();
  const askId = useContext(HeldAskContext);
  return useCallback(() => askReadHeld(client, askId), [askId, client]);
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

export function useReadWait(askId: string | undefined): string | null {
  const client = useQueryClient();
  return useCopies(client, (copies) =>
    askId !== undefined && copies?.pending.has(askId) === true ? THREAD_UNREAD_REFUSAL : null
  );
}

export function useReadWaitShown(askId: string | undefined): boolean {
  const client = useQueryClient();
  return useCopies(client, (copies) => askId !== undefined && copies?.pressed.has(askId) === true);
}

export function ReadWaitLine({
  id,
  mark,
  place,
}: {
  readonly id?: string;
  readonly mark?: Readonly<Record<string, string>>;
  readonly place?: "below" | "notes";
}): ReactNode {
  const shown = useReadWaitShown(useContext(HeldAskContext));
  const below = !useInHeldFoot();
  const tooltips = useTooltips();
  if (!shown || (place !== undefined && (place === "below") !== below)) return null;
  return (
    <p
      className={`text-xs ${tooltips ? textMutedOnSurface : pageQuietText}`}
      data-read-wait=""
      id={id}
      {...mark}
    >
      {THREAD_UNREAD_REFUSAL}
    </p>
  );
}
