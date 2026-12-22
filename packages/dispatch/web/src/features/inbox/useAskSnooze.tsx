import {
  type QueryClient,
  type QueryKey,
  type UseQueryResult,
  useQueryClient,
} from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useCallback,
  useMemo,
  useState,
  useSyncExternalStore,
} from "react";

import {
  askSnoozeRequest,
  askUnsnoozeRequest,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import { askThreadQuery, inboxQuery, issueOpenAsksQuery, myAsksKey } from "../../api/queries";
import { holdBackReads } from "../../api/query-client";
import type { AskRead, InboxRow } from "../../api/types";
import { snoozeWritten } from "../../api/write-events";
import type { KeptNote } from "../writes/KeptWriteNotice";
import { refusedByDispatch, SendStoppedError } from "../writes/keyed-write";
import { keptNote, stoppedNote } from "../writes/useKeyedWrite";
import { plainWrite, useWrites } from "../writes/write-store";
import { type AskRetryRefusals, useAskWrites, useInboxSubject, useInboxWrites } from "./ask-writes";

export type AskSnoozeState =
  | { readonly state: "loading" }
  | { readonly state: "error"; readonly retry: () => void }
  | { readonly state: "ready"; readonly until: string | null };

const INBOX_KEY = inboxQuery().queryKey;

/** Use the live Inbox or thread mark first. The host's snapshot fills in a missing mark without
 *  replacing a cached thread or starting a read. `null` means the ask is not snoozed. */
export function useAskSnoozeState(
  askId: string,
  enabled: boolean,
  inboxUntil: string | null | undefined,
  thread?: Pick<UseQueryResult<AskRead>, "data" | "isError" | "refetch">,
  hostUntil?: string | null
): AskSnoozeState {
  const client = useQueryClient();
  const readsCache = enabled && inboxUntil === undefined;
  // A disabled QueryObserver can still replace the fetch options of the active Inbox read.
  const subscribe = useCallback(
    (changed: () => void) => {
      if (!readsCache) return () => {};
      return client.getQueryCache().subscribe(({ query, type }) => {
        if (
          (type === "added" || type === "updated" || type === "removed") &&
          query.queryKey.length === INBOX_KEY.length &&
          query.queryKey[0] === INBOX_KEY[0]
        ) {
          changed();
        }
      });
    },
    [client, readsCache]
  );
  const carried = useSyncExternalStore(subscribe, () =>
    readsCache
      ? client.getQueryData<InboxRow[]>(INBOX_KEY)?.find((row) => row.id === askId)?.snoozed_until
      : undefined
  );
  if (!enabled || inboxUntil !== undefined) return { state: "ready", until: inboxUntil ?? null };
  if (carried !== undefined) return { state: "ready", until: carried };
  const until = thread?.data?.mark?.snoozed_until;
  if (until !== undefined) return { state: "ready", until };
  if (hostUntil !== undefined) return { state: "ready", until: hostUntil };
  if (thread?.isError) return { state: "error", retry: () => void thread.refetch() };
  return { state: "loading" };
}

function refreshThreadSnooze(queryClient: QueryClient, askId: string): void {
  void queryClient.invalidateQueries({
    exact: true,
    predicate: ({ state }) => (state.data as AskRead | undefined)?.mark !== undefined,
    queryKey: askThreadQuery(askId).queryKey,
  });
}

export interface AskSnoozeWrite {
  /** The server's reason after a refused save, or what one the reader stopped may have done and
   *  what Retry does with it, until the next attempt. */
  error: string | undefined;
  /** True after a save failed until the next attempt starts. */
  failed: boolean;
  /** A snooze of this ask a reload ended without Dispatch's verdict, which the control drawn for
   *  the ask shows while it is drawn, as Pending changes does too (`KeyedWriteResult.kept`): what
   *  it says - not sent, not confirmed, or Dispatch's refusal of the control's own Retry of it -
   *  and its Retry and Discard; `undefined` while none is kept. */
  kept: KeptNote | undefined;
  /** True while a save of this ask is out: the Inbox's own, or one no control of it pressed
   *  (`KeyedWriteResult.keptPending`). */
  pending: boolean;
  /** What the in-flight write is doing, and `undefined` when none is: the moment a snooze is
   *  saving, or `null` for an un-snooze - for a kept one, as its request says
   *  (`KeyedWriteResult.keptPendingRequest`). The optimistic update has already moved the row by
   *  the time it renders, so this - not the row's own `snoozed_until` - is what the reader
   *  just asked for. */
  pendingUntil: string | null | undefined;
  /** Repeats the failed save. */
  retry: () => void;
  /** Snoozes the row until `until` (RFC3339), or brings it back with null. */
  submit: (until: string | null) => void;
}

/** What a snooze that ended without Dispatch's verdict says of itself (`stoppedWriteNote`):
 *  which way it went - a snooze, or bringing the row back - and what it does once it lands. Said
 *  of the snooze, not in a composer's words of a message. */
const SNOOZE_STOPPED_WORDS = {
  made: "saved",
  snooze: "the snooze",
  unsnooze: "the un-snooze",
} as const;

/** The subject a snooze of the ask `askId` is of (`WriteSpec.subject`), which the control drawn
 *  for that ask takes a kept one up by. */
function snoozeSubject(askId: string): string {
  return `snooze:${askId}`;
}

/** Which way a kept save goes, read from the request the store holds of it: `null` for one that
 *  brings the row back (a `DELETE`), the moment it saves for a snooze (`askSnoozeRequest`'s
 *  `snoozed_until`), and `undefined` for a request that says neither. */
function keptSnoozeUntil(request: WriteRequest): string | null | undefined {
  if (request.method === "DELETE") return null;
  const until = (request.body as { readonly snoozed_until?: unknown } | undefined)?.snoozed_until;
  return typeof until === "string" ? until : undefined;
}

/** One press of a row's snooze: the ask it is of, and the moment, or `null` to bring it back. */
interface AskSnoozePress {
  readonly askId: string;
  readonly until: string | null;
}

/** A snooze is a `PUT`, and bringing the row back a `DELETE`. */
function snoozeMethod({ until }: AskSnoozePress): WriteMethod {
  return until === null ? "DELETE" : "PUT";
}

/** The ask a press of a snooze is of. */
function snoozeAsk({ askId }: AskSnoozePress): string {
  return askId;
}

/** Puts back on each inbox cache in `previous` - the caches as they stood before the press - the
 *  moment each of `asks` had there, or none (`null`) where that cache held no row for it, and
 *  leaves every other row as it is now. */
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

/** What every control drawn for one ask in an Inbox shows of the Inbox's snooze write of it
 *  (`AskSnoozeWrites.of`): what a control reads of the ask's snooze subject beside it is the
 *  control's (`useAskSnooze`). */
export type AskSnoozeShown = Omit<AskSnoozeWrite, "kept">;

/** Every row's snooze write in one Inbox (`useAskSnoozeWrites`). */
export interface AskSnoozeWrites {
  /** The asks whose snooze write is out or failed, which the Inbox marks as the reader's own
   *  writes (`AskWrites.live`). */
  readonly live: ReadonlySet<string>;
  /** The asks whose snooze write is out. The Inbox keeps each one's row in the band the reader
   *  saw it in until the write lands (`heldRow`). A refused or stopped write is not out, so the
   *  next read of the Inbox places its row. */
  readonly out: ReadonlySet<string>;
  /** The snooze write of `askId`. Every control drawn for that ask shows this one write. */
  readonly of: (askId: string) => AskSnoozeShown;
  /** Whether the write pressed under `key` is a snooze of this Inbox's (`AskWrites.owns`). */
  readonly owns: (key: string) => boolean;
  /** Dispatch's refusals of a control's own Retry of a kept snooze, held by ask
   *  (`AskWrites.retries`). */
  readonly retries: AskRetryRefusals;
}

/**
 * The snooze writes of the Inbox around a control (`useAskSnoozeWrites`). Each Inbox provides its
 * own (`AskSnoozeWritesProvider`): the page's and the drawer's are separate. A row's Snooze is
 * drawn only inside an Inbox, so a control with no provider is a mistake in the code, and
 * `useInboxWrites` throws for it.
 */
export const AskSnoozeContext = createContext<AskSnoozeWrites | undefined>(undefined);

/** Makes the snooze writes of one Inbox (`useAskSnoozeWrites`) and provides them to `children`.
 *  The writes' own steps re-render this component alone: what it draws re-renders only when the
 *  writes it provides change. */
export function AskSnoozeWritesProvider({
  children,
  issueKey,
}: {
  children: ReactNode;
  issueKey?: string;
}): ReactNode {
  return <AskSnoozeContext value={useAskSnoozeWrites(issueKey)}>{children}</AskSnoozeContext>;
}

/**
 * The snooze write of `askId` in the Inbox around the control (`AskSnoozeContext`), with what the
 * control reads of the ask's snoozes beside it (`snooze:<ask id>`, `useInboxSubject`): a save a
 * reload ended without Dispatch's verdict, which it says - not sent, not confirmed, or Dispatch's
 * refusal of a control's own Retry of it, which the Inbox holds with the ask, so a control drawn
 * after the one that pressed says it too - with Retry and Discard (`kept`), beside its row in
 * Pending changes; and one no control of the Inbox pressed that is out - a reload's resume,
 * Pending changes' Retry, the control's own Retry of a kept one - which holds the control as its
 * own does, with its direction read from its request.
 * No snooze control draws a late state (the shell's Pending changes says a late save), so no
 * control takes the Inbox's save as its own live one.
 */
export function useAskSnooze(askId: string): AskSnoozeWrite {
  const writes = useInboxWrites(AskSnoozeContext);
  const { kept, keptPending, keptPendingRequest } = useInboxSubject(
    writes,
    askId,
    { drawnFor: snoozeSubject(askId) },
    false
  );
  const write = writes.of(askId);
  return {
    ...write,
    kept:
      kept === undefined
        ? undefined
        : {
            alert: kept.alert,
            discard: kept.discard,
            // A kept write is read back as its request, whose method says which way it went.
            note: keptNote(
              kept,
              kept.method === "DELETE"
                ? SNOOZE_STOPPED_WORDS.unsnooze
                : SNOOZE_STOPPED_WORDS.snooze,
              SNOOZE_STOPPED_WORDS.made
            ),
            retry: kept.retry,
          },
    pending: write.pending || keptPending,
    // Busy label for a kept write reads which way it goes from `keptPendingRequest`.
    pendingUntil: write.pending
      ? write.pendingUntil
      : keptPendingRequest === undefined
        ? undefined
        : keptSnoozeUntil(keptPendingRequest),
  };
}

/**
 * The one way the SPA writes a row's snooze, for every row of one Inbox. The new moment lands on
 * every inbox cache at once, the ask's own moment is put back if the server refuses, and the list
 * and the reader's ask counts (`myAsksKey`, which the Inbox number reads and which leave a
 * snoozed ask out) refetch once the save settles - the same shape as the issue field writes,
 * without their cross-surface caches: a snooze is on the ask and shows nowhere else.
 *
 * The Inbox holds these writes by ask (`useAskWrites`), and the control that pressed holds none
 * of them. A control can go while its write is out: the reading column's head goes when the
 * reader moves the selection. So the row stays in the band the reader saw it in until its write
 * lands (`out`), and moves into `Snoozed` (or back out) then - save under the Blocked on you
 * narrowing, which lists no snoozed ask and keeps the row only while the reader's hand is on it.
 * A refusal stays with the ask until its next press, and every control drawn for the ask shows
 * it, with its Retry. A refused or stopped write holds no row: the rollback has put the row's
 * moment back, and the next read of the Inbox places it. The rollback puts back that one ask's
 * moment, as the bulk form's does (`useAskSnoozeMany`), and leaves every other row as it is now:
 * another ask's snooze can have landed since the press, and the list as it stood before the press
 * would draw that ask again in the band it left, with nothing naming it, until the next read
 * takes it out again.
 *
 * Each press carries the ask it is of: a Retry runs the newest render's `request` with the
 * press's own values (`useKeyedWrite`), so every byte a Retry sends rides in the press. The Retry
 * of a press the reader stopped makes that press again under its key; the Retry of a press
 * Dispatch refused is a new press of the same values (`useAskWrites`).
 *
 * The save is made from its request alone, so the store keeps it from the press, and the ask's
 * (`snooze:<ask id>`): after a reload that ended it without Dispatch's verdict, the control drawn
 * for the ask says it was not sent, or that Dispatch has not confirmed it, with Retry and Discard
 * (`useAskSnooze`'s `kept`), and Pending changes names the same write too, with no alert of its
 * own.
 */
export function useAskSnoozeWrites(issueKey?: string): AskSnoozeWrites {
  const queryClient = useQueryClient();
  const inboxKey = inboxQuery().queryKey;
  const openAsksKey = issueKey === undefined ? undefined : issueOpenAsksQuery(issueKey).queryKey;
  // A read asked while a snooze is out waits until Dispatch has taken it (its answer or the
  // viewer's snooze event), so it cannot put back the row's moment from before the press.
  const writes = useAskWrites(snoozeAsk, {
    holds: () => ({
      endsOn: snoozeWritten,
      keys: openAsksKey === undefined ? [inboxKey] : [inboxKey, openAsksKey],
    }),
    // The row says why its snooze was refused, not the shell's pending-writes notice.
    inline: true,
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
    onSettled: (_data, _error, press) => {
      void queryClient.invalidateQueries({ queryKey: inboxKey });
      void queryClient.invalidateQueries({ queryKey: myAsksKey });
      refreshThreadSnooze(queryClient, press.askId);
      if (openAsksKey !== undefined) {
        void queryClient.invalidateQueries({ exact: true, queryKey: openAsksKey });
      }
    },
    // A snooze is a `PUT`, and bringing the row back a `DELETE` (`snoozeMethod`).
    request: (press): WriteRequest =>
      press.until === null
        ? askUnsnoozeRequest(press.askId)
        : askSnoozeRequest(press.askId, press.until),
    subject: (press) => snoozeSubject(press.askId),
    target: () => undefined,
  });
  return useMemo(
    () => ({
      live: writes.live,
      of: (askId: string): AskSnoozeShown => {
        const entry = writes.newest.get(askId);
        return {
          // A save the reader stopped may have been made, and Retry makes it again: the stop is
          // said of the snooze, not in a composer's words of a message.
          error:
            entry?.state !== "failed"
              ? undefined
              : (stoppedNote(
                  { error: entry.failure, method: snoozeMethod(entry.press) },
                  entry.press.until === null
                    ? SNOOZE_STOPPED_WORDS.unsnooze
                    : SNOOZE_STOPPED_WORDS.snooze,
                  SNOOZE_STOPPED_WORDS.made
                ) ?? entry.failure.message),
          failed: entry?.state === "failed",
          pending: entry?.state === "out",
          pendingUntil: entry?.state === "out" ? entry.press.until : undefined,
          retry: () => writes.retry(askId),
          submit: (until) => writes.press({ askId, until }),
        };
      },
      out: writes.out,
      owns: writes.owns,
      retries: writes.retries,
    }),
    [writes]
  );
}

/** One ask whose snooze Dispatch did not confirm: one it refused, with the reason it gave - the
 *  same message the per-row control shows, so a sign-out never reads like a validation refusal -
 *  or one the reader stopped (`stopped`), which may have been saved and is no refusal, so it
 *  carries no reason. */
export type AskSnoozeFailure =
  | { readonly askId: string; readonly reason: string; readonly stopped: false }
  | { readonly askId: string; readonly stopped: true };

export interface AskSnoozeManyWrite {
  /** True while a bulk save is in flight. */
  pending: boolean;
  /** Snoozes every id until `until` (RFC3339); resolves with the asks the server refused. */
  submit: (
    ids: readonly string[],
    until: string
  ) => Promise<{ failed: readonly AskSnoozeFailure[] }>;
}

/**
 * The bulk form of a row's snooze (`useAskSnoozeWrites`), over the same route once per ask: the
 * marked rows take the moment on the pick through the same optimistic write on every inbox
 * cache, and the list and the reader's ask counts refetch once the whole set has settled.
 * Outside the Blocked on you narrowing, which lists no snoozed ask and keeps a row only while the
 * reader's hand is on it, the Inbox keeps the rows where the reader saw them until `submit`'s
 * promise settles (`useInboxSelection`'s `snoozing`), so they move into `Snoozed` once the whole
 * set has landed.
 * Each ask is a write of its own, under a key of its own and tried until Dispatch decides it, so
 * a transport failure is tried again rather than counted a refusal, and each settles on its own:
 * a refusal rolls back that row alone - to the moment it had before, not to null, which would
 * un-snooze a row that was already deferred - and the ones the server took stay where they
 * landed. A read of the Inbox asked while the set is out waits until the last of them is decided,
 * or until as many snooze events as asks have come, as a row's own snooze's does; an ask
 * Dispatch refused with no earlier attempt of its snooze that may have landed unseen publishes no
 * event, and the hold waits for none of it.
 */
export function useAskSnoozeMany(): AskSnoozeManyWrite {
  const queryClient = useQueryClient();
  const writes = useWrites();
  const inboxKey = inboxQuery().queryKey;
  const [pending, setPending] = useState(0);
  return {
    pending: pending > 0,
    submit: async (ids, until) => {
      // Built before anything is written down: the builder refuses an id the route's pattern has
      // no value for, and a refusal here, inside `ids.map` below, would escape `submit` after the
      // optimistic write with `pending` raised and no row rolled back. No caller sends an empty
      // id, so this is where that stays true rather than a case to handle.
      const writeOf = ids.map((id) => ({ id, request: askSnoozeRequest(id, until) }));
      setPending((count) => count + 1);
      const release = holdBackReads(queryClient, {
        endsOn: snoozeWritten,
        events: ids.length,
        keys: [inboxKey],
      });
      let failed: AskSnoozeFailure[];
      // How many of the asks Dispatch refused with no earlier attempt of their snooze that may
      // have landed unseen (`refusedByDispatch`), which publish no event.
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
          if (reason instanceof SendStoppedError) return [{ askId, stopped: true }];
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
        // Whatever happens above: a hold left on would keep every read of the Inbox waiting.
        release(refusals);
      }
      void queryClient.invalidateQueries({ queryKey: inboxKey });
      for (const id of ids) {
        refreshThreadSnooze(queryClient, id);
      }
      void queryClient.invalidateQueries({ queryKey: myAsksKey });
      setPending((count) => count - 1);
      return { failed };
    },
  };
}
