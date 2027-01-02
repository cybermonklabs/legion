import type { InboxRow } from "@legion/contracts";
import {
  partialMatchKey,
  type Query,
  type QueryClient,
  type QueryKey,
  useQueries,
  useQueryClient,
} from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useMemo,
  useState,
  useSyncExternalStore,
} from "react";
import { askSnoozeRequest, type WriteRequest } from "../../api/client";
import { inboxAsksKeys, inboxKey, inboxQuery, myAsksKey, myInboxKey } from "../../api/queries";
import { holdBackReads } from "../../api/query-client";
import { snoozeWritten } from "../../api/write-events";
import type { WritePress } from "../../components/focus-place";
import type { KeptNote } from "../writes/KeptWriteNotice";
import { endedWithoutVerdict, refusedByDispatch, writeFailure } from "../writes/keyed-write";
import { keptNote } from "../writes/useKeyedWrite";
import { useWrites } from "../writes/useWrites";
import { plainWrite } from "../writes/write-kind";
import { type AskRetryRefusals, NO_INBOX, useAskWrites, useInboxSubject } from "./ask-writes";

export type AskSnoozeState =
  | { readonly state: "loading" }
  | { readonly state: "unlisted" }
  | { readonly state: "ready"; readonly until: string | null };

const UNLISTED = { state: "unlisted" } as const;

function listStands(query: Query): boolean {
  return (
    query.state.data !== undefined && (query.getObserversCount() > 0 || !query.state.isInvalidated)
  );
}

function filteredListStands(client: QueryClient): boolean {
  return client
    .getQueryCache()
    .findAll({ queryKey: inboxKey })
    .some((query) => query.queryKey.length > inboxKey.length && listStands(query));
}

function trustedSnooze(
  client: QueryClient,
  askId: string
): string | null | typeof UNLISTED | undefined {
  let read = false;
  let trusted: { readonly at: number; readonly row: InboxRow | undefined } | undefined;
  const ownRead = !filteredListStands(client);
  for (const query of client.getQueryCache().findAll({ queryKey: inboxKey })) {
    const own = query.queryKey.length === inboxKey.length;
    if (!listStands(query) && !(own && ownRead && query.state.data !== undefined)) {
      read ||= own && query.state.status === "error";
      continue;
    }
    read = true;
    const row = (query.state.data as InboxRow[]).find(({ id }) => id === askId);
    if (
      (own || row !== undefined) &&
      (trusted === undefined || query.state.dataUpdatedAt > trusted.at)
    ) {
      trusted = { at: query.state.dataUpdatedAt, row };
    }
  }
  if (trusted?.row !== undefined) return trusted.row.snoozed_until ?? null;
  return read ? UNLISTED : undefined;
}

export function useAskSnoozeState(
  askId: string,
  enabled: boolean,
  inboxUntil: string | null | undefined
): AskSnoozeState {
  const client = useQueryClient();
  const readsCache = enabled && inboxUntil === undefined;
  const subscribe = useCallback(
    (changed: () => void) => {
      if (!readsCache) return () => {};
      return client.getQueryCache().subscribe(({ query }) => {
        if (partialMatchKey(query.queryKey, inboxKey)) changed();
      });
    },
    [client, readsCache]
  );
  const carried = useSyncExternalStore(subscribe, () =>
    readsCache ? trustedSnooze(client, askId) : undefined
  );
  const readsOwnList = useSyncExternalStore(
    subscribe,
    () => readsCache && !filteredListStands(client)
  );
  useQueries({
    queries: [
      {
        ...inboxQuery(),
        refetchOnMount: (query: { state: { isInvalidated: boolean } }) => query.state.isInvalidated,
        retryOnMount: false,
      },
    ].filter(() => readsOwnList),
  });
  if (!enabled || inboxUntil !== undefined) return { state: "ready", until: inboxUntil ?? null };
  if (carried === undefined) return { state: "loading" };
  return typeof carried === "object" && carried !== null
    ? UNLISTED
    : { state: "ready", until: carried };
}

export interface AskSnoozeWrite {
  discard: () => void;
  error: string | undefined;
  failed: boolean;
  kept: KeptNote | undefined;
  pending: boolean;
  pendingUntil: string | null | undefined;
  retry: (() => void) | undefined;
  submit: (until: string | null) => void;
}

const SNOOZE_STOPPED_WORDS = {
  made: "saved",
  snooze: "the snooze",
  unsnooze: "the un-snooze",
} as const;

export function snoozeSubject(askId: string): string {
  return `snooze:${askId}`;
}

function keptSnoozeUntil({
  body,
  method,
}: Pick<WriteRequest, "body" | "method">): string | null | undefined {
  if (method === "DELETE") return null;
  const until = (body as { readonly snoozed_until?: unknown } | undefined)?.snoozed_until;
  return typeof until === "string" || until === null ? until : undefined;
}

function snoozeWords(until: string | null | undefined): string {
  return until === null ? SNOOZE_STOPPED_WORDS.unsnooze : SNOOZE_STOPPED_WORDS.snooze;
}

interface AskSnoozePress {
  readonly askId: string;
  readonly until: string | null;
}

function snoozeAsk({ askId }: AskSnoozePress): string {
  return askId;
}

function requestOf({ askId, until }: AskSnoozePress) {
  return askSnoozeRequest(askId, until);
}

function putSnoozesBack(
  queryClient: QueryClient,
  previous: readonly (readonly [QueryKey, InboxRow[] | undefined])[],
  asks: ReadonlySet<string>
): void {
  for (const [key, data] of previous) {
    const before = new Map((data ?? []).map((row) => [row.id, row.snoozed_until]));
    queryClient.setQueryData<InboxRow[]>(key, (current) =>
      current?.map((row) =>
        asks.has(row.id) ? { ...row, snoozed_until: before.get(row.id) ?? null } : row
      )
    );
  }
}

export type AskSnoozeShown = Omit<AskSnoozeWrite, "kept">;

export interface AskSnoozeWrites {
  readonly live: ReadonlySet<string>;
  readonly out: ReadonlySet<string>;
  readonly of: (askId: string) => AskSnoozeShown;
  readonly owns: (key: string) => boolean;
  readonly pressOf: (askId: string) => WritePress;
  readonly retries: AskRetryRefusals;
}

export const AskSnoozeContext = createContext<AskSnoozeWrites | undefined>(undefined);

export function AskSnoozeWritesProvider({ children }: { children: ReactNode }): ReactNode {
  return <AskSnoozeContext value={useAskSnoozeWrites()}>{children}</AskSnoozeContext>;
}

const NO_SNOOZE: AskSnoozeShown = {
  discard: () => {},
  error: undefined,
  failed: false,
  pending: false,
  pendingUntil: undefined,
  retry: undefined,
  submit: () => {},
};

export function useAskSnooze(askId: string | undefined): AskSnoozeWrite {
  const writes = useContext(AskSnoozeContext);
  if (askId !== undefined && writes === undefined) {
    throw new Error("An ask's snooze is drawn outside an Inbox");
  }
  const { kept, keptPending, keptPendingRequest } = useInboxSubject(
    writes ?? NO_INBOX,
    askId ?? "",
    { drawnFor: askId === undefined ? undefined : snoozeSubject(askId) },
    false
  );
  const write = askId === undefined ? NO_SNOOZE : (writes?.of(askId) ?? NO_SNOOZE);
  return {
    ...write,
    kept:
      kept === undefined
        ? undefined
        : {
            alert: kept.alert,
            discard: kept.discard,
            note: keptNote(kept, snoozeWords(keptSnoozeUntil(kept)), SNOOZE_STOPPED_WORDS.made),
            retry: kept.retry,
          },
    pending: write.pending || keptPending,
    pendingUntil: write.pending
      ? write.pendingUntil
      : keptPendingRequest === undefined
        ? undefined
        : keptSnoozeUntil(keptPendingRequest),
  };
}

export function useAskSnoozeWrites(): AskSnoozeWrites {
  const queryClient = useQueryClient();
  const writes = useAskWrites(snoozeAsk, {
    holds: () => ({ endsOn: snoozeWritten, keys: inboxAsksKeys(queryClient) }),
    inline: true,
    replacesRefused: () => true,
    label: ({ until }: AskSnoozePress) => (until === null ? "Ask brought back now" : "Ask snoozed"),
    made: SNOOZE_STOPPED_WORDS.made,
    onMutate: async (press) => {
      await queryClient.cancelQueries({ queryKey: inboxKey });
      const previous = queryClient.getQueriesData<InboxRow[]>({ queryKey: inboxKey });
      queryClient.setQueriesData<InboxRow[]>({ queryKey: inboxKey }, (current) =>
        current?.map((row) =>
          row.id === press.askId ? { ...row, snoozed_until: press.until } : row
        )
      );
      return previous;
    },
    onError: (_error, press, previous) => {
      putSnoozesBack(queryClient, previous ?? [], new Set([press.askId]));
    },
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: inboxKey });
      void queryClient.invalidateQueries({ queryKey: myAsksKey });
      void queryClient.invalidateQueries({ queryKey: myInboxKey });
    },
    request: requestOf,
    subject: (press) => snoozeSubject(press.askId),
    target: () => undefined,
  });
  return useMemo(
    () => ({
      live: writes.live,
      of: (askId: string): AskSnoozeShown => {
        const entry = writes.newest.get(askId);
        const failure =
          entry?.state !== "failed"
            ? undefined
            : writeFailure(
                { error: entry.failure, method: requestOf(entry.press).method },
                snoozeWords(entry.press.until),
                SNOOZE_STOPPED_WORDS.made,
                entry.failure.message
              );
        return {
          discard: () => writes.forget(askId),
          error: failure?.message,
          failed: entry?.state === "failed",
          pending: entry?.state === "out",
          pendingUntil: entry?.state === "out" ? entry.press.until : undefined,
          retry: failure?.retryable === false ? undefined : () => writes.retry(askId),
          submit: (until) => writes.press({ askId, until }),
        };
      },
      out: writes.out,
      owns: writes.owns,
      pressOf: (askId: string) => {
        const entry = writes.newest.get(askId);
        return entry === undefined || entry.press.until === null ? null : entry.madeUnder;
      },
      retries: writes.retries,
    }),
    [writes]
  );
}

export type AskSnoozeFailure =
  | { readonly askId: string; readonly reason: string; readonly stopped: false }
  | { readonly askId: string; readonly refusal: Error; readonly stopped: true };

export interface AskSnoozeManyWrite {
  pending: boolean;
  submit: (
    ids: readonly string[],
    until: string
  ) => Promise<{ failed: readonly AskSnoozeFailure[] }>;
}

export function useAskSnoozeMany(): AskSnoozeManyWrite {
  const queryClient = useQueryClient();
  const writes = useWrites();
  const [pending, setPending] = useState(0);
  return {
    pending: pending > 0,
    submit: async (ids, until) => {
      const writeOf = ids.map((id) => ({ id, request: askSnoozeRequest(id, until) }));
      setPending((count) => count + 1);
      const release = holdBackReads(queryClient, {
        endsOn: snoozeWritten,
        events: ids.length,
        keys: inboxAsksKeys(queryClient),
      });
      let failed: AskSnoozeFailure[];
      let refusals = 0;
      try {
        await queryClient.cancelQueries({ queryKey: inboxKey });
        const previous = queryClient.getQueriesData<InboxRow[]>({ queryKey: inboxKey });
        const marked = new Set(ids);
        queryClient.setQueriesData<InboxRow[]>({ queryKey: inboxKey }, (current) =>
          current?.map((row) => (marked.has(row.id) ? { ...row, snoozed_until: until } : row))
        );
        const results = await Promise.allSettled(
          writeOf.map(({ id, request }) =>
            writes.run({
              detail: null,
              inline: true,
              kind: plainWrite,
              label: "Ask snoozed",
              made: SNOOZE_STOPPED_WORDS.made,
              presentation: "indicator",
              request,
              target: `ask-snooze:${id}`,
            })
          )
        );
        failed = ids.flatMap((askId, index): AskSnoozeFailure[] => {
          const result = results[index];
          if (result === undefined || result.status !== "rejected") return [];
          const reason: unknown = result.reason;
          if (reason instanceof Error && endedWithoutVerdict(reason)) {
            return [{ askId, refusal: reason, stopped: true }];
          }
          return [
            {
              askId,
              reason: reason instanceof Error ? reason.message : String(reason),
              stopped: false,
            },
          ];
        });
        refusals = results.filter(
          (result) => result.status === "rejected" && refusedByDispatch(result.reason)
        ).length;
        const refused = new Set(failed.map(({ askId }) => askId));
        if (refused.size > 0) {
          putSnoozesBack(queryClient, previous, refused);
        }
      } finally {
        release(refusals);
      }
      void queryClient.invalidateQueries({ queryKey: inboxKey });
      void queryClient.invalidateQueries({ queryKey: myAsksKey });
      void queryClient.invalidateQueries({ queryKey: myInboxKey });
      setPending((count) => count - 1);
      return { failed };
    },
  };
}
