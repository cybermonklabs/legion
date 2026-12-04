import { useQueryClient } from "@tanstack/react-query";

import { askHandOnRequest } from "../../api/client";
import { inboxQuery, whoAmIQuery } from "../../api/queries";
import type { Ask, InboxRow } from "../../api/types";
import { askWritten } from "../../api/write-events";
import { keptNote, livePress, stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { invalidateOwnerReads } from "./owner-reads";

export interface AskHandOnWrite {
  /** The server's reason after a refused hand-on, or what one the reader stopped may have done
   *  and what Retry does with it, until the next attempt. */
  error: string | undefined;
  /** True after a hand-on failed until the next attempt starts. */
  failed: boolean;
  /** A hand-on of this ask a reload ended without Dispatch's verdict, which the control drawn
   *  for the ask shows while it is drawn, as Pending changes does too (`KeyedWriteResult.kept`):
   *  what it says - not sent, or not confirmed - and its Retry, under its own key, and Discard;
   *  `undefined` while none is kept. */
  kept:
    | { readonly discard: () => void; readonly note: string; readonly retry: () => void }
    | undefined;
  /** The ask the newest hand-on is of while that write is in flight or failed, which the list
   *  around the card holds (`hand-on-live.ts`, `useLiveRegistration`); `undefined` while none
   *  is. */
  liveAskId: string | undefined;
  pending: boolean;
  /** Repeats the failed hand-on. */
  retry: () => void;
  /** Hands the ask to `askedOf`, the email of somebody who has signed in. */
  submit: (askedOf: string) => void;
}

/** What a hand-on that ended without Dispatch's verdict says of itself (`stoppedWriteNote`):
 *  what it is, and what it does once it lands. */
export const HAND_ON_STOPPED_WORDS = {
  made: "made",
  what: "the hand-on of this question",
} as const;

/** The subject a hand-on of the ask `askId` is of (`WriteSpec.subject`), which the control drawn
 *  for that ask takes a kept one up by. */
function handOnSubject(askId: string): string {
  return `hand-on:${askId}`;
}

/**
 * The one way the SPA hands an ask to a person. The new person lands on every inbox cache at
 * once, so the row leaves the list it was in and joins theirs on the press, rolls back if the
 * server refuses, and every read carrying the ask - the Inbox and its owner's lists
 * (`invalidateOwnerReads`), and the ask's own thread - refetches once the hand-on settles, the
 * same shape as `useAskSnooze`, over `PUT /api/v1/asks/{id}/asked-of`.
 *
 * What is patched is what the server will answer with: `waiting_on_person`, which is the person
 * named either way, and the three stored fields behind it - `asked_of`, empty when the ask was
 * handed to the assignee of its own issue, since an empty field means the ask follows that
 * issue again; `asked_of_by`, the reader; and `asked_of_at`, now. The reader is taken from the
 * `/auth/whoami` read the shell already holds rather than read again: it is in the cache before
 * any card can be pressed, and a hand-on made without it leaves the pair unnamed until the
 * refetch answers.
 *
 * Each press carries the ask it hands on: `retry()` runs the newest render's `request` and
 * callbacks with the press's own values (`useKeyedWrite`), and a host may draw one card for one
 * ask after another, so a Retry hands the stopped press's ask to the person picked for it, and
 * what it patches, reads again and holds in the list while it is live (`liveAskId`) are that
 * ask's, whichever ask the hook is rendered for by then.
 *
 * The hand-on is made from its request alone, so the store keeps it from the press, and the
 * ask's (`hand-on:<ask id>`): after a reload that ended it without Dispatch's verdict, the control
 * drawn for the ask says it was not sent, or that Dispatch has not confirmed it, with Retry and
 * Discard (`kept`), and Pending changes names the same write too, with no alert of its own.
 */
export function useAskHandOn(ask: Ask): AskHandOnWrite {
  const queryClient = useQueryClient();
  const inboxKey = inboxQuery().queryKey;
  // The card says why its hand-on was refused, where the reader pressed it. A read of the Inbox
  // asked while the hand-on is out waits until Dispatch has taken it (its answer or the ask's
  // `ask.asked_of` event): Dispatch can answer it before, with the person from before the press.
  const mutation = useKeyedWrite({
    drawnFor: handOnSubject(ask.id),
    holds: (press: { ask: Ask; askedOf: string }) => ({
      endsOn: askWritten(press.ask.id, ["ask.asked_of"]),
      keys: [inboxKey],
    }),
    inline: true,
    label: ({ askedOf }) => `Ask handed to ${askedOf}`,
    made: HAND_ON_STOPPED_WORDS.made,
    onMutate: async (press) => {
      await queryClient.cancelQueries({ queryKey: inboxKey });
      const previous = queryClient.getQueriesData<InboxRow[]>({ queryKey: inboxKey });
      const by = queryClient.getQueryData(whoAmIQuery().queryKey)?.login ?? null;
      const at = new Date().toISOString();
      queryClient.setQueriesData<InboxRow[]>({ queryKey: inboxKey }, (current) =>
        current?.map((row) =>
          row.id === press.ask.id
            ? {
                ...row,
                // Naming the assignee of the ask's own issue stores no person: the ask
                // follows that issue again, and whom it waits on is the person named either
                // way.
                asked_of: press.askedOf === (row.issue?.assignee ?? null) ? null : press.askedOf,
                asked_of_by: by,
                asked_of_at: at,
                waiting_on_person: press.askedOf,
              }
            : row
        )
      );
      return previous;
    },
    onError: (_error, _press, previous) => {
      for (const [key, data] of previous ?? []) {
        queryClient.setQueryData(key, data);
      }
    },
    onSettled: (_data, _error, press) => {
      // Every surface that draws this ask follows the write, not the `ask.asked_of` event that
      // lands after it: on the issue page, in a document's margin and in its ask block the card
      // reads the ask from its owner's list, where the control's own value comes from, so an
      // Inbox-only refresh would snap the picker back to the person before the hand-on.
      invalidateOwnerReads(queryClient, press.ask);
      // The Inbox's own Reply-thread card is the one surface that reads the ask from its thread
      // instead (`ThreadBody`, `askThreadQuery`), which is kept for the session and never goes
      // stale of itself. It is read again here rather than in `invalidateOwnerReads`, whose
      // other caller - `useAskAnswerForm` - already refreshes that thread in each branch that
      // moves it, and whose own subject is the reads that carry an ask besides its own thread.
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", press.ask.id] });
    },
    request: (press) => askHandOnRequest(press.ask.id, press.askedOf),
    subject: (press) => handOnSubject(press.ask.id),
    target: () => undefined,
  });
  const { kept } = mutation;
  return {
    // A hand-on the reader stopped may have been made, and Retry makes it again (`retry`): the
    // error's own words are a composer's, of a message.
    error:
      stoppedNote(mutation, HAND_ON_STOPPED_WORDS.what, HAND_ON_STOPPED_WORDS.made) ??
      mutation.error?.message,
    failed: mutation.isError,
    kept:
      kept === undefined
        ? undefined
        : {
            discard: kept.discard,
            note: keptNote(kept, HAND_ON_STOPPED_WORDS.what, HAND_ON_STOPPED_WORDS.made),
            retry: kept.retry,
          },
    liveAskId: livePress(mutation)?.ask.id,
    // A kept hand-on of this ask that is out (`keptPending`) - made again by a Retry, the
    // control's, another surface's or Pending changes', or resumed by a reload - holds it as its
    // own press does while it is out.
    pending: mutation.isPending || mutation.keptPending,
    retry: mutation.retry,
    submit: (askedOf) => mutation.mutate({ ask, askedOf }),
  };
}
