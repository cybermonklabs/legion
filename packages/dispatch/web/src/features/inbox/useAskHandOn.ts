import type { Ask, InboxRow } from "@legion/contracts";
import { type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { createContext, useContext, useMemo } from "react";
import { askHandOnRequest } from "../../api/client";
import {
  inboxAsksKeys,
  inboxKey,
  inboxThreadsKey,
  myAsksKey,
  myInboxKey,
  whoAmIQuery,
} from "../../api/queries";
import { useReadBound } from "../../api/read-bound";
import { askWritten } from "../../api/write-events";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import type { KeptNote } from "../writes/KeptWriteNotice";
import { type EndedWrite, type WriteFailure, writeFailure } from "../writes/keyed-write";
import {
  type KeptSurfaceWrite,
  type KeyedWriteOptions,
  keptNote,
  type SubjectWrites,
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
  retry: (() => void) | undefined;
  submit: (askedOf: string) => void;
}

export const HAND_ON_STOPPED_WORDS = {
  made: "made",
  what: "the hand-on of this question",
} as const;

export function handOnSubject(askId: string): string {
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
    replacesRefused: () => true,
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
      const ownerRead = Promise.all([
        invalidateOwnerReads(queryClient, press.ask),
        queryClient.invalidateQueries({ queryKey: inboxThreadsKey }),
      ]);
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

function handOnFailure(
  error: Error | null,
  { method, repeatActsAgain }: Pick<EndedWrite, "method" | "repeatActsAgain">
): WriteFailure | undefined {
  if (error === null) return undefined;
  const { made, what } = HAND_ON_STOPPED_WORDS;
  return writeFailure({ error, method, repeatActsAgain }, what, made, error.message);
}

export function useAskHandOn(ask: Ask, drawn = true): AskHandOnWrite {
  const [, holdThrough] = useReadBound(["asks", ask.issue_key]);
  const mutation = useKeyedWrite({
    ...handOnWrite(useQueryClient(), holdThrough),
    drawnFor: drawn ? handOnSubject(ask.id) : undefined,
  });
  const failure = handOnFailure(mutation.error, mutation);
  return {
    error: failure?.message,
    failed: mutation.isError,
    kept: keptHandOn(mutation.kept),
    pending: mutation.isPending || mutation.keptPending,
    retry: failure?.retryable === false ? undefined : mutation.retry,
    submit: (askedOf) => mutation.mutate({ ask, askedOf }),
  };
}

export type AskHandOnShown = Omit<AskHandOnWrite, "kept">;

export interface AskHandOnWrites {
  readonly live: ReadonlySet<string>;
  readonly out: ReadonlySet<string>;
  readonly pressOf: (askId: string) => WritePress;
  readonly pressTo: (askId: string, login: string | undefined) => WritePress;
  readonly of: (ask: Ask) => AskHandOnShown;
  readonly owns: (key: string) => boolean;
  readonly retries: AskRetryRefusals;
}

export function useAskHandOnWrites(): AskHandOnWrites {
  const [, holdThrough] = useReadBound(inboxKey);
  const writes = useAskWrites(pressAsk, handOnWrite(useQueryClient(), holdThrough), () => true);
  return useMemo(
    () => ({
      live: writes.live,
      of: (ask: Ask): AskHandOnShown => {
        const entry = writes.newest.get(ask.id);
        const failure =
          entry?.state === "failed"
            ? handOnFailure(entry.failure, askHandOnRequest(ask.id, entry.press.askedOf))
            : undefined;
        return {
          error: failure?.message,
          failed: entry?.state === "failed",
          pending: entry?.state === "out",
          retry: failure?.retryable === false ? undefined : () => writes.retry(ask.id),
          submit: (askedOf) => writes.press({ ask, askedOf }),
        };
      },
      out: writes.out,
      owns: writes.owns,
      pressOf: (askId: string) => {
        const entry = writes.newest.get(askId);
        return entry === undefined || entry.state === "landed" ? null : entry.madeUnder;
      },
      pressTo: (askId: string, login: string | undefined) => {
        const entry = writes.newest.get(askId);
        return entry?.press.askedOf === login ? (entry?.madeUnder ?? null) : null;
      },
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
