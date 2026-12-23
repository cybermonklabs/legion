import { type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { createContext, useContext, useMemo } from "react";

import { askHandOnRequest, type WriteMethod } from "../../api/client";
import { inboxAsksKeys, inboxKey, myAsksKey, myInboxKey, whoAmIQuery } from "../../api/queries";
import { useReadBound } from "../../api/read-bound";
import type { Ask, InboxRow } from "../../api/types";
import { askWritten } from "../../api/write-events";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import type { KeptNote } from "../writes/KeptWriteNotice";
import {
  type KeptSurfaceWrite,
  type KeyedWriteOptions,
  keptNote,
  type SubjectWrites,
  stoppedNote,
  useKeyedWrite,
} from "../writes/useKeyedWrite";
import {
  type AskPress,
  type AskRetryRefusals,
  NO_INBOX,
  pressAsk,
  useAskWrites,
  useInboxSubject,
} from "./ask-writes";
import { invalidateOwnerReads } from "./owner-reads";

export interface AskHandOnWrite {
  error: string | undefined;
  failed: boolean;
  kept: KeptNote | undefined;
  pending: boolean;
  retry: () => void;
  submit: (askedOf: string) => void;
}

export const HAND_ON_STOPPED_WORDS = {
  made: "made",
  what: "the hand-on of this question",
} as const;

function handOnSubject(askId: string): string {
  return `hand-on:${askId}`;
}

function keptHandOn(kept: KeptSurfaceWrite | undefined): AskHandOnWrite["kept"] {
  return kept === undefined
    ? undefined
    : {
        alert: kept.alert,
        discard: kept.discard,
        note: keptNote(kept, HAND_ON_STOPPED_WORDS.what, HAND_ON_STOPPED_WORDS.made),
        retry: kept.retry,
      };
}

interface HandOnPress extends AskPress {
  readonly askedOf: string;
}

const HAND_ON_METHOD: WriteMethod = "PUT";

/**
 * What every hand-on is written with, by a card's own write (`useAskHandOn`) and by an Inbox's
 * (`useAskHandOnWrites`) alike, over `PUT /api/v1/asks/{id}/asked-of`. The new person lands on
 * every inbox cache at once, so the row leaves the list it was in and joins theirs on the press,
 * rolls back if the server refuses, and every read carrying the ask - the Inbox and its owner's
 * lists (`invalidateOwnerReads`), the ask's own thread, and the reader's ask counts (`myAsksKey`,
 * which count whom it waits on) - refetches once the hand-on settles.
 *
 * What is patched is what the server will answer with: `waiting_on_person`, which is the person
 * named either way, and the three stored fields behind it - `asked_of`, empty when the ask was
 * handed to the assignee of its own issue, since an empty field means the ask follows that
 * issue again; `asked_of_by`, the reader; and `asked_of_at`, now. The reader is taken from the
 * `/auth/whoami` read the shell already holds rather than read again: it is in the cache before
 * any card can be pressed, and a hand-on made without it leaves the pair unnamed until the
 * refetch answers.
 *
 * Each press carries the ask it hands on: a Retry runs the newest render's `request` and
 * callbacks with the press's own values (`useKeyedWrite`), and a host may draw one card for one
 * ask after another, so a Retry hands the stopped press's ask to the person picked for it, and
 * what it patches and reads again are that ask's, whichever ask the card is drawn for by then.
 *
 * The hand-on is made from its request alone, so the store keeps it from the press, and the
 * ask's (`hand-on:<ask id>`): after a reload that ended it without Dispatch's verdict, the control
 * drawn for the ask says it was not sent, or that Dispatch has not confirmed it, with Retry and
 * Discard (`kept`), and Pending changes names the same write too, with no alert of its own.
 *
 * A landed hand-on stays out until those reads answer, with the press it began under kept live
 * (`holdThrough`, `useReadBound`).
 */
function handOnWrite(
  queryClient: QueryClient,
  holdThrough: (read: Promise<unknown>, press: WritePress) => Promise<void>
): KeyedWriteOptions<
  unknown,
  HandOnPress,
  { focusPress: WritePress; previous: [QueryKey, InboxRow[] | undefined][] }
> {
  return {
    holds: (press) => ({
      endsOn: askWritten(press.ask.id, ["ask.asked_of"]),
      keys: inboxAsksKeys(queryClient),
    }),
    inline: true,
    label: ({ askedOf }) => `Ask handed to ${askedOf}`,
    made: HAND_ON_STOPPED_WORDS.made,
    onMutate: async (press) => {
      const focusPress = pressOfWrite();
      await queryClient.cancelQueries({ queryKey: inboxKey });
      const previous = queryClient.getQueriesData<InboxRow[]>({ queryKey: inboxKey });
      const by = queryClient.getQueryData(whoAmIQuery().queryKey)?.login ?? null;
      const at = new Date().toISOString();
      queryClient.setQueriesData<InboxRow[]>({ queryKey: inboxKey }, (current) =>
        current?.map((row) =>
          row.id === press.ask.id
            ? {
                ...row,
                asked_of: press.askedOf === (row.issue?.assignee ?? null) ? null : press.askedOf,
                asked_of_by: by,
                asked_of_at: at,
                waiting_on_person: press.askedOf,
              }
            : row
        )
      );
      return { focusPress, previous };
    },
    onError: (_error, _press, context) => {
      for (const [key, data] of context?.previous ?? []) {
        queryClient.setQueryData(key, data);
      }
    },
    onSettled: (_data, error, press, context) => {
      const ownerRead = invalidateOwnerReads(queryClient, press.ask);
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", press.ask.id] });
      void queryClient.invalidateQueries({ queryKey: myAsksKey });
      void queryClient.invalidateQueries({ queryKey: myInboxKey });
      if (error === null) return holdThrough(ownerRead, context?.focusPress ?? null);
    },
    request: (press) => askHandOnRequest(press.ask.id, press.askedOf),
    subject: (press) => handOnSubject(press.ask.id),
    target: () => undefined,
  };
}

export function useAskHandOn(ask: Ask, drawn = true): AskHandOnWrite {
  const [, holdThrough] = useReadBound(["asks", ask.issue_key]);
  const mutation = useKeyedWrite({
    ...handOnWrite(useQueryClient(), holdThrough),
    drawnFor: drawn ? handOnSubject(ask.id) : undefined,
  });
  return {
    error:
      stoppedNote(mutation, HAND_ON_STOPPED_WORDS.what, HAND_ON_STOPPED_WORDS.made) ??
      mutation.error?.message,
    failed: mutation.isError,
    kept: keptHandOn(mutation.kept),
    pending: mutation.isPending || mutation.keptPending,
    retry: mutation.retry,
    submit: (askedOf) => mutation.mutate({ ask, askedOf }),
  };
}

export type AskHandOnShown = Omit<AskHandOnWrite, "kept">;

export interface AskHandOnWrites {
  readonly live: ReadonlySet<string>;
  readonly out: ReadonlySet<string>;
  /** The press the reader made the newest hand-on of `askId` under (`pressOfWrite`), out, landed
   *  or failed; null where none is held (`AskPressState.madeUnder`). */
  readonly pressOf: (askId: string) => WritePress;
  readonly of: (ask: Ask) => AskHandOnShown;
  readonly owns: (key: string) => boolean;
  readonly retries: AskRetryRefusals;
}

export function useAskHandOnWrites(): AskHandOnWrites {
  const [, holdThrough] = useReadBound(inboxKey);
  const writes = useAskWrites(pressAsk, handOnWrite(useQueryClient(), holdThrough));
  return useMemo(
    () => ({
      live: writes.live,
      of: (ask: Ask): AskHandOnShown => {
        const entry = writes.newest.get(ask.id);
        return {
          error:
            entry?.state !== "failed"
              ? undefined
              : (stoppedNote(
                  { error: entry.failure, method: HAND_ON_METHOD },
                  HAND_ON_STOPPED_WORDS.what,
                  HAND_ON_STOPPED_WORDS.made
                ) ?? entry.failure.message),
          failed: entry?.state === "failed",
          pending: entry?.state === "out",
          retry: () => writes.retry(ask.id),
          submit: (askedOf) => writes.press({ ask, askedOf }),
        };
      },
      out: writes.out,
      owns: writes.owns,
      pressOf: (askId: string) => writes.newest.get(askId)?.madeUnder ?? null,
      retries: writes.retries,
    }),
    [writes]
  );
}

export function useInboxAskHandOn(writes: AskHandOnWrites, ask: Ask): AskHandOnWrite {
  const subject = useInboxSubject(writes, ask.id, { drawnFor: handOnSubject(ask.id) }, false);
  return inboxHandOn(writes.of(ask), subject);
}

function inboxHandOn(write: AskHandOnShown, subject: SubjectWrites): AskHandOnWrite {
  return {
    ...write,
    kept: keptHandOn(subject.kept),
    pending: write.pending || subject.keptPending,
  };
}

export function useCardAskHandOn(ask: Ask, drawn: boolean): AskHandOnWrite {
  const inbox = useContext(AskHandOnWritesContext);
  const own = useAskHandOn(ask, drawn && inbox === undefined);
  const subject = useInboxSubject(
    inbox ?? NO_INBOX,
    ask.id,
    { drawnFor: drawn && inbox !== undefined ? handOnSubject(ask.id) : undefined },
    false
  );
  return inbox === undefined ? own : inboxHandOn(inbox.of(ask), subject);
}

export const AskHandOnWritesContext = createContext<AskHandOnWrites | undefined>(undefined);
