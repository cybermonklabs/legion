import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { askSnoozeRequest, askUnsnoozeRequest, type WriteRequest } from "../../api/client";
import { inboxQuery } from "../../api/queries";
import { holdBackReads } from "../../api/query-client";
import type { InboxRow } from "../../api/types";
import { snoozeWritten } from "../../api/write-events";
import { refusedByDispatch, SendStoppedError } from "../writes/keyed-write";
import {
  type KeptSurfaceWrite,
  keptNote,
  livePress,
  stoppedNote,
  useKeyedWrite,
} from "../writes/useKeyedWrite";
import { plainWrite, useWrites } from "../writes/write-store";

export interface AskSnoozeWrite {
  /** The server's reason after a refused save, or what one the reader stopped may have done and
   *  what Retry does with it, until the next attempt. */
  error: string | undefined;
  /** True after a save failed until the next attempt starts. */
  failed: boolean;
  /** A snooze of this ask a reload ended without Dispatch's verdict, which the control drawn for
   *  the ask shows while it is drawn, as Pending changes does too (`KeyedWriteResult.kept`): what
   *  it says - not sent, or not confirmed - and its Retry and Discard; `undefined` while none is
   *  kept. */
  kept:
    | { readonly discard: () => void; readonly note: string; readonly retry: () => void }
    | undefined;
  /** The ask the newest save is of while that save is in flight or failed, which the list around
   *  the row holds (`useLiveRegistration`); `undefined` while none is. */
  liveAskId: string | undefined;
  /** True while a save is out: the control's own press, or a kept one it made again. */
  pending: boolean;
  /** What the in-flight write is doing, and `undefined` when none is: the moment a snooze is
   *  saving, or `null` for an un-snooze. The optimistic update has already moved the row by
   *  the time it renders, so this - not the row's own `snoozed_until` - is what the reader
   *  just asked for. */
  pendingUntil: string | null | undefined;
  /** Repeats the failed save. */
  retry: () => void;
  /** Snoozes the row until `until` (RFC3339), or brings it back with null. */
  submit: (until: string | null) => void;
}

/** One press of a row's snooze: the ask it is of, and the moment, or `null` to bring it back. */
interface AskSnoozePress {
  readonly askId: string;
  readonly until: string | null;
}

/** What a snooze that ended without Dispatch's verdict says of itself (`stoppedWriteNote`):
 *  which way it went - a snooze, or bringing the row back - and what it does once it lands. */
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

/** Which way a kept save goes, read from the request it was kept as: `null` for one that brings
 *  the row back (a `DELETE`), else the moment it saves (`askSnoozeRequest`'s `snoozed_until`). */
function keptSnoozeUntil(kept: Pick<KeptSurfaceWrite, "body" | "method">): string | null {
  if (kept.method === "DELETE") return null;
  const until = (kept.body as { readonly snoozed_until?: unknown } | undefined)?.snoozed_until;
  return typeof until === "string" ? until : "";
}

/**
 * The one way the SPA writes a row's snooze. The new moment lands on every inbox cache at once,
 * so the row drops into `Later` (or climbs back out) on the click, rolls back if the server
 * refuses, and the list refetches once the save settles - the same shape as the issue field
 * writes, without their cross-surface caches: a snooze is on the ask and shows nowhere else.
 *
 * Each press carries the ask it is of: `retry()` runs the newest render's `request` with the
 * press's own values (`useKeyedWrite`), so every byte a Retry sends rides in the press. A host
 * may draw the row's control for one ask after another, so the Retry of a press the reader
 * stopped is of that press's ask, and so is the ask the save holds in the list while it is live
 * (`liveAskId`), whichever ask the hook is rendered for by then.
 *
 * The save is made from its request alone, so the store keeps it from the press, and the ask's
 * (`snooze:<ask id>`): after a reload that ended it without Dispatch's verdict, the control drawn
 * for the ask says it was not sent, or that Dispatch has not confirmed it, with Retry and Discard
 * (`kept`), and Pending changes names the same write too, with no alert of its own.
 */
export function useAskSnooze(askId: string): AskSnoozeWrite {
  const queryClient = useQueryClient();
  const inboxKey = inboxQuery().queryKey;
  // The row says why its snooze was refused, where the reader pressed it. A read of the Inbox
  // asked while the snooze is out waits until Dispatch has taken it (its answer or the viewer's
  // snooze event): Dispatch can answer it before, with the row's moment from before the press.
  const mutation = useKeyedWrite({
    drawnFor: snoozeSubject(askId),
    holds: () => ({ endsOn: snoozeWritten, keys: [inboxKey] }),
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
    onError: (_error, _press, previous) => {
      for (const [key, data] of previous ?? []) {
        queryClient.setQueryData(key, data);
      }
    },
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: inboxKey });
    },
    // A snooze is a `PUT`, and bringing the row back a `DELETE`.
    request: (press): WriteRequest =>
      press.until === null
        ? askUnsnoozeRequest(press.askId)
        : askSnoozeRequest(press.askId, press.until),
    subject: (press) => snoozeSubject(press.askId),
    target: () => undefined,
  });
  const { kept } = mutation;
  // Which way a kept save the control made again goes - the moment it saves, or `null` for one
  // that brings the row back - read from the request it was kept as, so the control's busy label
  // says it while it is out as it says a press's own (`pendingUntil`).
  const [keptUntil, setKeptUntil] = useState<string | null | undefined>(undefined);
  return {
    // A save the reader stopped may have been made, and Retry makes it again (`retry`): the
    // error's own words are a composer's, of a message.
    error:
      stoppedNote(
        mutation,
        mutation.variables?.until === null
          ? SNOOZE_STOPPED_WORDS.unsnooze
          : SNOOZE_STOPPED_WORDS.snooze,
        SNOOZE_STOPPED_WORDS.made
      ) ?? mutation.error?.message,
    failed: mutation.isError,
    kept:
      kept === undefined
        ? undefined
        : {
            discard: kept.discard,
            // A kept write is read back as its request, whose method says which way it went.
            note: keptNote(
              kept,
              kept.method === "DELETE"
                ? SNOOZE_STOPPED_WORDS.unsnooze
                : SNOOZE_STOPPED_WORDS.snooze,
              SNOOZE_STOPPED_WORDS.made
            ),
            retry: () => {
              setKeptUntil(keptSnoozeUntil(kept));
              kept.retry();
            },
          },
    liveAskId: livePress(mutation)?.askId,
    // A kept snooze the control made again holds it as its own press does while it is out.
    pending: mutation.isPending || mutation.keptPending,
    pendingUntil: mutation.isPending
      ? mutation.variables?.until
      : mutation.keptPending
        ? keptUntil
        : undefined,
    retry: mutation.retry,
    submit: (until) => mutation.mutate({ askId, until }),
  };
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
 * The bulk form of `useAskSnooze`, over the same route once per ask: the marked rows drop into
 * `Later` on the pick through the same optimistic write on every inbox cache, and the list
 * refetches once the whole set has settled. Each ask is a write of its own, under a key of its own
 * and tried until Dispatch decides it, so a transport failure is tried again rather than counted a
 * refusal, and each settles on its own: a refusal rolls back that row alone - to the moment it had
 * before, not to null, which would un-snooze a row that was already deferred - and the ones the
 * server took stay where they landed. A read of the Inbox asked while the set is out waits until
 * the last of them is decided, or until as many snooze events as asks have come, as the single
 * snooze's does; an ask Dispatch refused with no earlier attempt of its snooze that may have
 * landed unseen publishes no event, and the hold waits for none of it.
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
        for (const [key, data] of refused.size === 0 ? [] : previous) {
          const before = new Map((data ?? []).map((row) => [row.id, row.snoozed_until]));
          queryClient.setQueryData<InboxRow[]>(key, (current) =>
            current?.map((row) =>
              refused.has(row.id) ? { ...row, snoozed_until: before.get(row.id) ?? null } : row
            )
          );
        }
      } finally {
        // Whatever happens above: a hold left on would keep every read of the Inbox waiting.
        release(refusals);
      }
      void queryClient.invalidateQueries({ queryKey: inboxKey });
      setPending((count) => count - 1);
      return { failed };
    },
  };
}
