import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";

import type { WriteBounds, WriteMethod } from "../../api/client";
import { inboxQuery } from "../../api/queries";
import type { Ask, InboxRow } from "../../api/types";
import { askWritten } from "../../api/write-events";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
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

interface AnswerAttempt {
  readonly before: InboxRowsBefore;
  readonly focus: WritePress;
}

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
  readonly mutationKey?: MutationKey;
  readonly write: (variables: TVariables, bounds: WriteBounds) => Promise<TData>;
  /** How the write removes its open Inbox row, if it removes one at all. */
  readonly removal?: (variables: TVariables) => "none" | "optimistic" | "on_read";
  readonly onPress?: (variables: TVariables) => void;
  readonly refreshesUnanswered?: (variables: TVariables) => boolean;
  /** Called after the row is back, so a refusal the surface reads is read on the restored list. */
  readonly onError?: (error: Error, variables: TVariables, before: InboxRowsBefore) => void;
  readonly onSettled?: () => void;
  readonly onSuccess?: (
    data: TData | null,
    variables: TVariables,
    focus: WritePress
  ) => void | Promise<void>;
}

/**
 * The reader's own answer or decline. An Inbox Send leaves its row until a server read.
 * Other writes that remove a row do so optimistically and restore it on refusal.
 *
 * The write is registered before any optimistic removal, so the column can keep the form
 * that shows its inline refusal. The registration is cleared once the write lands or its
 * form stops showing it. An optimistic removal holds the Inbox read until the write's answer,
 * its `ask.answered` or `ask.resolved` event, or the write deadline.
 */
export function useOutstandingAnswerWrite<TData, TVariables extends AskPress>({
  label,
  method,
  mutationKey,
  onError,
  onPress,
  onSettled,
  onSuccess,
  refreshesUnanswered,
  removal = () => "optimistic",
  write,
}: OutstandingAnswerWriteOptions<TData, TVariables>): KeyedWriteResult<
  TData,
  TVariables,
  AnswerAttempt
> {
  const queryClient = useQueryClient();
  const mutation = useKeyedWrite<TData, TVariables, AnswerAttempt>({
    holds: (press) => ({
      endsOn: askWritten(press.ask.id, ["ask.answered", "ask.resolved"]),
      keys: removal(press) === "optimistic" ? [inboxQuery().queryKey] : [],
    }),
    inline: true,
    label,
    method,
    mutationKey,
    refreshesUnanswered,
    write,
    onMutate: async (press) => {
      const focus = pressOfWrite();
      outstanding.set(press.ask.id, press);
      onPress?.(press);
      if (removal(press) !== "optimistic") return { before: undefined, focus };
      await queryClient.cancelQueries({ queryKey: inboxQuery().queryKey });
      const rows = queryClient.getQueryData<InboxRow[]>(inboxQuery().queryKey);
      queryClient.setQueryData<InboxRow[]>(inboxQuery().queryKey, (current) =>
        current?.filter((row) => row.id !== press.ask.id)
      );
      return { before: { rows }, focus };
    },
    onError: (error, variables, attempt) => {
      const before = attempt?.before;
      if (before !== undefined) {
        queryClient.setQueryData(inboxQuery().queryKey, before.rows);
        void queryClient.invalidateQueries({ queryKey: inboxQuery().queryKey });
      }
      onError?.(error, variables, before);
    },
    onSettled,
    onSuccess: (data, press, attempt) => onSuccess?.(data, press, attempt.focus),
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
