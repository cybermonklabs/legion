import { type QueryClient, useQueryClient } from "@tanstack/react-query";

import type { WriteBounds, WriteMethod } from "../../api/client";
import { inboxQuery } from "../../api/queries";
import type { Ask, InboxRow } from "../../api/types";
import { askWritten } from "../../api/write-events";
import {
  type KeyedWriteResult,
  livePress,
  useKeyedWrite,
  useLiveRegistration,
} from "../writes/useKeyedWrite";

/**
 * The asks whose answer the reader has sent and the server has not decided, by ask id: the write
 * is in flight, or it was refused and the card still holds that refusal under their answer.
 *
 * It lives beside the drafts (`answer-drafts.ts`) for the same reason they do: what the reader
 * has put into an ask belongs to the ask, not to the form holding it, and the reading column
 * reads it from outside every card (`pane-selection.ts`, `paneAsk`). The column's card can be the
 * document's own - a question written as a decision block, drawn by `ProofDocument` - which takes
 * no prop of the Inbox's, so the form registers itself here rather than reporting upward as
 * `SnoozeControl` and `AssignToMe` do.
 *
 * What it is for: `useOutstandingAnswerWrite` below usually drops the row from `["inbox"]`
 * the moment the answer goes out. Without this hold the column would hand the selection on
 * at once and unmount the card that wrote - and that card is the only surface a refused
 * answer is shown on, since `useKeyedWrite({inline: true})` lets a refused write go from the
 * store. The hold is the rule a deferred row already follows (`snoozing` in `Inbox.tsx`): the
 * write's own liveness keeps the question where the reader pressed it, released once the server
 * decides it.
 *
 * No listeners: the column reads this at the commit the row leaves, which is a commit the
 * optimistic removal itself causes, and the write's own state re-renders every surface showing it.
 */
const outstanding = new Set<string>();

/** Holds the ask while the reader's own answer to it is outstanding, or lets it go. */
export function markAnswerOutstanding(askId: string, held: boolean): void {
  if (held) outstanding.add(askId);
  else outstanding.delete(askId);
}

/** Whether the reader's own answer to `askId` is still the server's to decide. */
export function answerOutstanding(askId: string): boolean {
  return outstanding.has(askId);
}

/** Forgets every hold. The unit-test preload calls it after each test, since the store outlives
 *  any one render. */
export function resetOutstandingAnswers(): void {
  outstanding.clear();
}

/** The Inbox rows to restore on refusal. Only an optimistic removal takes a snapshot. */
type InboxRowsBefore = { readonly rows: InboxRow[] | undefined } | undefined;

/** What every press of an answer or a decline carries: the ask it is of. `retry()` runs the
 *  newest render's `write` and callbacks with the press's own values (`useKeyedWrite`), and a
 *  host may draw one card for one ask after another, so the ask a write is sent to, the row it
 *  takes out of the Inbox and the ask it holds are the press's, whichever ask the card shows. */
export interface AskPress {
  readonly ask: Ask;
  /** The open margin card stays in its list until Dispatch returns the answered ask. */
  readonly deferRowRemoval?: true;
}

/** What an answer or a decline is written with, beyond what the hold itself does. */
export interface OutstandingAnswerWriteOptions<TData, TVariables extends AskPress> {
  /** What the shell's pending-writes indicator names this write, in the reader's words. */
  readonly label: (variables: TVariables) => string;
  /** The method of the request `write` makes (`KeyedWriteMade`). */
  readonly method: WriteMethod;
  readonly write: (variables: TVariables, bounds: WriteBounds) => Promise<TData>;
  /** False for a press that leaves the Inbox alone. Every press removes its row by default. */
  readonly removesRow?: (variables: TVariables) => boolean;
  /** Called after the row is back, so a refusal the surface reads is read on the restored list. */
  readonly onError?: (error: Error, variables: TVariables, before: InboxRowsBefore) => void;
  readonly onSettled?: () => void;
  readonly onSuccess?: (data: TData | null, variables: TVariables) => void;
}

function removeInboxRow(queryClient: QueryClient, id: string): void {
  queryClient.setQueryData<InboxRow[]>(inboxQuery().queryKey, (current) =>
    current?.filter((row) => row.id !== id)
  );
}

/**
 * The reader's own answer to an ask, or their decline of it, as one write. It holds the ask here
 * while the answer is theirs to finish. It normally removes the row before sending and restores
 * it on refusal; a press with `deferRowRemoval` removes it only if the response contains the ask.
 *
 * The order is the point, and it is why the two writes share this rather than each keeping its
 * own copy. The hold is registered before the row goes, never a commit after it: the reading
 * column reads the hold at the commit the removal below makes, and a hold arriving later would
 * reach it once the card about to show a refusal had been unmounted with the question.
 *
 * The write is inline (`useKeyedWrite`): the surface that wrote shows the refusal itself, over
 * what the reader wrote, so the shell's indicator carries the write only while it is out. The
 * hold lasts the same `pending || failed` liveness the snooze reports its own write by
 * (`SnoozeControl`), let go when the server decides the answer, when the form is reset, and when
 * the card goes. A write that removes the row holds the Inbox's reads so a stale read cannot
 * undo the removal. A live event may end that hold early for an optimistic removal, but not for
 * a deferred removal: the event's refetch could remove the card before the response arrives.
 * Both holds are bounded by `SEND_DEADLINE_MS`.
 */
export function useOutstandingAnswerWrite<TData, TVariables extends AskPress>({
  label,
  method,
  onError,
  onSettled,
  onSuccess,
  removesRow,
  write,
}: OutstandingAnswerWriteOptions<TData, TVariables>): KeyedWriteResult<
  TData,
  TVariables,
  InboxRowsBefore
> {
  const queryClient = useQueryClient();
  const mutation = useKeyedWrite<TData, TVariables, InboxRowsBefore>({
    holds: (press) => {
      const keys = removesRow === undefined || removesRow(press) ? [inboxQuery().queryKey] : [];
      return press.deferRowRemoval
        ? { keys }
        : { endsOn: askWritten(press.ask.id, ["ask.answered", "ask.resolved"]), keys };
    },
    inline: true,
    label,
    method,
    write,
    onMutate: async (press) => {
      if (removesRow !== undefined && !removesRow(press)) return undefined;
      markAnswerOutstanding(press.ask.id, true);
      await queryClient.cancelQueries({ queryKey: inboxQuery().queryKey });
      if (press.deferRowRemoval) return undefined;
      const rows = queryClient.getQueryData<InboxRow[]>(inboxQuery().queryKey);
      removeInboxRow(queryClient, press.ask.id);
      return { rows };
    },
    onError: (error, variables, before) => {
      if (before !== undefined) {
        queryClient.setQueryData(inboxQuery().queryKey, before.rows);
      }
      if (before !== undefined || variables.deferRowRemoval) {
        void queryClient.invalidateQueries({ queryKey: inboxQuery().queryKey });
      }
      onError?.(error, variables, before);
    },
    onSettled,
    onSuccess: (data, press) => {
      // The form may observe the row before it goes. With no response body, its invalidation
      // reads the actual Inbox instead of assuming the row can be removed.
      onSuccess?.(data, press);
      if (press.deferRowRemoval && data !== null) removeInboxRow(queryClient, press.ask.id);
    },
  });
  // The ask held is the newest press's, the one whose answer is still out or refused.
  useLiveRegistration(livePress(mutation)?.ask.id, markAnswerOutstanding);
  return mutation;
}
