import { useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";

import type { WriteBounds, WriteMethod } from "../../api/client";
import { inboxQuery } from "../../api/queries";
import type { Ask, InboxRow } from "../../api/types";
import { askWritten } from "../../api/write-events";
import { type KeyedWriteResult, livePress, useKeyedWrite } from "../writes/useKeyedWrite";

/**
 * The reader's live answers and declines, by ask id: a write is out or refused and its card
 * still shows the refusal. The pane reads this beside the draft when a row leaves the list.
 * It keeps the card that made the write even if a read dropped its row before the write settled.
 *
 * The Inbox reads the press again when attributing a row's removal. A newer press must not
 * inherit an earlier answer's success. No listeners are needed: the list reads this on its
 * own commits and the card reads the write state directly.
 */
const outstanding = new Map<string, AskPress>();

/** The live attempt, including a refusal that is still shown on its card. */
export function outstandingAnswerPress(askId: string): AskPress | undefined {
  return outstanding.get(askId);
}

/** Whether the reader's answer is out or still shown with a refusal. */
export function answerOutstanding(askId: string): boolean {
  return outstanding.has(askId);
}

/** Forgets every hold. The unit-test preload calls it after each test, since the store outlives
 *  any one render. */
export function resetOutstandingAnswers(): void {
  outstanding.clear();
}

/** Rows stashed before an optimistic removal so a refusal can restore them. Inbox Send waits
 *  for the server read and has nothing to restore. */
type InboxRowsBefore = { readonly rows: InboxRow[] | undefined } | undefined;

/** What every press of an answer or a decline carries: the ask it is of. `retry()` runs the
 *  newest render's `write` and callbacks with the press's own values (`useKeyedWrite`), and a
 *  host may draw one card for one ask after another, so the ask a write is sent to, the row it
 *  takes out of the Inbox and the ask it holds are the press's, whichever ask the card shows. */
export interface AskPress {
  readonly ask: Ask;
}

/** What an answer or a decline is written with, beyond what the hold itself does. */
export interface OutstandingAnswerWriteOptions<TData, TVariables extends AskPress> {
  /** What the shell's pending-writes indicator names this write, in the reader's words. */
  readonly label: (variables: TVariables) => string;
  /** The method of the request `write` makes (`KeyedWriteMade`). */
  readonly method: WriteMethod;
  readonly write: (variables: TVariables, bounds: WriteBounds) => Promise<TData>;
  /** False if the write does not remove an open row. A write that removes a row holds its
   *  Inbox read and normally updates the cached rows on the press, unless it uses `removeOnRead`. */
  readonly removesRow?: (variables: TVariables) => boolean;
  /** Inbox Send keeps its row until the server read rather than dropping it on the press. */
  readonly removeOnRead?: (variables: TVariables) => boolean;
  /** Called after the row is back, so a refusal the surface reads is read on the restored list. */
  readonly onError?: (error: Error, variables: TVariables, before: InboxRowsBefore) => void;
  readonly onSettled?: () => void;
  readonly onSuccess?: (data: TData | null, variables: TVariables) => void;
}

/**
 * The reader's own answer or decline. An Inbox Send leaves its row until a server read.
 * Other writes that remove a row do so optimistically and restore it on refusal.
 *
 * The write is registered before any optimistic removal, so the column can keep the form
 * that shows its inline refusal. The registration is cleared once the write lands or its
 * form stops showing it. A write that removes a row also holds the Inbox read until the
 * write's answer, its `ask.answered` or `ask.resolved` event, or the write deadline.
 */
export function useOutstandingAnswerWrite<TData, TVariables extends AskPress>({
  label,
  method,
  onError,
  onSettled,
  onSuccess,
  removesRow,
  removeOnRead,
  write,
}: OutstandingAnswerWriteOptions<TData, TVariables>): KeyedWriteResult<
  TData,
  TVariables,
  InboxRowsBefore
> {
  const queryClient = useQueryClient();
  const mutation = useKeyedWrite<TData, TVariables, InboxRowsBefore>({
    holds: (press) => ({
      endsOn: askWritten(press.ask.id, ["ask.answered", "ask.resolved"]),
      keys: removesRow === undefined || removesRow(press) ? [inboxQuery().queryKey] : [],
    }),
    inline: true,
    label,
    method,
    write,
    onMutate: async (press) => {
      outstanding.set(press.ask.id, press);
      if (removesRow !== undefined && !removesRow(press)) return undefined;
      if (removeOnRead?.(press)) return undefined;
      await queryClient.cancelQueries({ queryKey: inboxQuery().queryKey });
      const rows = queryClient.getQueryData<InboxRow[]>(inboxQuery().queryKey);
      queryClient.setQueryData<InboxRow[]>(inboxQuery().queryKey, (current) =>
        current?.filter((row) => row.id !== press.ask.id)
      );
      return { rows };
    },
    onError: (error, variables, before) => {
      if (before !== undefined) {
        queryClient.setQueryData(inboxQuery().queryKey, before.rows);
        void queryClient.invalidateQueries({ queryKey: inboxQuery().queryKey });
      }
      onError?.(error, variables, before);
    },
    onSettled,
    onSuccess,
  });
  const live = livePress(mutation);
  useEffect(() => {
    if (live === undefined) return;
    return () => {
      if (outstanding.get(live.ask.id) === live) outstanding.delete(live.ask.id);
    };
  }, [live]);
  return mutation;
}
