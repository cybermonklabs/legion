import { type QueryClient, useMutationState, useQueryClient } from "@tanstack/react-query";
import {
  type Context,
  createContext,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { api, type WriteBounds, type WriteMethod, type WriteRequest } from "../../api/client";
import { inboxQuery, myAsksKey } from "../../api/queries";
import type { InboxRow } from "../../api/types";
import { askWritten } from "../../api/write-events";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { SendStoppedError } from "../writes/keyed-write";
import {
  type KeyedPress,
  type KeyedWriteOptions,
  type SubjectWrites,
  useKeyedWrite,
} from "../writes/useKeyedWrite";
import type { Write } from "../writes/write-store";
import {
  type AskPress,
  type AskRetryRefusals,
  NO_INBOX,
  pressAsk,
  useAskWrites,
  useInboxSubject,
} from "./ask-writes";

/**
 * The asks whose answer, decline, question back or reply the reader has sent and the server has
 * not decided, by ask id: the write is out, or it was refused and the card still holds that
 * refusal under their answer.
 *
 * The Inbox's own writes hold the ask's **row** where the reader saw it (`out` below, and
 * `heldRow`). This holds the **column**: a question the server withdraws while the reader is
 * answering it stays in the reading column, drawn closed with what they answered under it, on
 * every surface that draws the card (`pane-selection.ts`, `paneRow`; the row that a withdrawn
 * question the reader was answering keeps its text in the column). It is a module's own set,
 * not the Inbox's state, because the card the column draws can be the document's own, which
 * takes nothing of the Inbox's, and because the column reads it in the very commit the write's
 * optimistic update drops the row - a commit no effect of the Inbox's has run in yet.
 */
const outstanding = new Set<string>();

/** Whether the reader's own write of `askId` is out or refused (`outstanding`). */
export function answerOutstanding(askId: string): boolean {
  return outstanding.has(askId);
}

/** Forgets every held ask: the unit suite's `afterEach`, so a write one row left out does not
 *  hold the next row's column on that ask id. */
export function resetOutstandingAnswers(): void {
  outstanding.clear();
}

/** The mutation key of every answer, decline, question back and reply, by whichever surface it is
 *  pressed (`outstandingAnswerWrite`), which `useAsksTakenOut` reads the presses by. */
const OUTSTANDING_ANSWER_KEY = ["outstanding-answer"];

/** The rows the Inbox read held before the write took its ask's row out, kept so a refused write
 *  puts them back, and when the write landed, which `useAsksTakenOut` reads. Undefined where the
 *  write left the Inbox alone - a change to an answer the server has already recorded, whose ask
 *  has no open row there, or an Inbox Send, which waits for the server's read of the Inbox - and
 *  so kept nothing. */
type InboxRowsBefore = { readonly rows: InboxRow[] | undefined; landedAt?: number } | undefined;

/** What a press keeps from its `onMutate` to its answer: the rows it took out of the Inbox's
 *  read, and the press it began under (`pressOfWrite`), which a hold after its answer takes. */
interface AnswerAttempt {
  readonly before: InboxRowsBefore;
  readonly focus: WritePress;
}

/** What an answer, a decline, a question back or a reply is written with, beyond what the write
 *  itself does with the Inbox's row. */
export interface OutstandingAnswerWriteOptions<TData, TVariables extends AskPress> {
  /** The subject this surface is drawn for now (`KeyedWriteOptions.drawnFor`). */
  readonly drawnFor?: string;
  /** Surfaces sharing a store can only handle each other's presses when their scopes agree. */
  readonly scope?: string;
  /** What the shell's pending-writes indicator names this write, in the reader's words. */
  readonly label: (variables: TVariables) => string;
  /** What the write does once it lands, in the reader's words (`KeyedWriteOptions.made`). */
  readonly made?: string;
  /** The request the press sends (`KeyedWriteMade`), kept from the press so a reload with nothing
   *  sent still keeps the write. */
  readonly request: (variables: TVariables) => WriteRequest<TData>;
  /** The attempt that makes `request` where the surface wraps it, which must make that same
   *  request (`KeyedWriteMade`). Left out, each attempt sends `request` as it is. */
  readonly write?: (variables: TVariables, bounds: WriteBounds) => Promise<TData>;
  /** Names the surface subject each press belongs to (`KeyedWriteOptions.subject`). */
  readonly subject?: (variables: TVariables) => string;
  /** Whether a press takes its ask's row out of the Inbox: false for one that leaves it alone.
   *  Read as each press goes - for its hold on the Inbox's reads, then for the removal, in the
   *  one step - so a refusal restores exactly what that press took out. Every press does by
   *  default. */
  readonly removesRow?: (variables: TVariables) => boolean;
  /** Called as each press goes, before its row comes out: an Inbox Send tells the Inbox which
   *  rows it keeps until the read after the send (`useInboxOwnSend`). */
  readonly onPress?: (variables: TVariables) => void;
  /** Whether a press's own `onSuccess` reads again what a landing with no answer from Dispatch
   *  leaves unread, so the writes read nothing more for it (`WriteSpec.refreshesUnanswered`). */
  readonly refreshesUnanswered?: (variables: TVariables) => boolean;
  /** Called after the row is back, so a refusal the surface reads is read on the restored list. */
  readonly onError?: (error: Error, variables: TVariables, before: InboxRowsBefore) => void;
  /** Called for a kept Retry's refusal (`KeyedWriteOptions.onKeptError`). Under `KeptRetryHold`,
   *  the hold chooses the surface, which may be a remounted instance. Return `true` where the
   *  surface keeps the refusal in a store that outlives it, so the Inbox holds nothing more. */
  // biome-ignore lint/suspicious/noConfusingVoidType: a surface that keeps no refusal in a store of its own hands a callback that answers nothing, which stays valid and reads as no `true`
  readonly onKeptError?: (error: Error, write: Write) => boolean | void;
  /** Called when a kept write of `drawnFor` that this hook instance did not press lands, with the
   *  body of the request `kept.retry()` made again (`KeyedWriteOptions.onKeptSuccess`). */
  readonly onKeptSuccess?: (data: TData | null, write: Write, body?: unknown) => void;
  readonly onSettled?: () => void;
  /** Called once Dispatch has taken the press, with the press it began under (`pressOfWrite`).
   *  The surface's own write stays pending until a promise it answers settles: an Inbox Send's
   *  read of the Inbox after it (`holdReadThrough`). */
  readonly onSuccess?: (
    data: TData | null,
    variables: TVariables,
    focus: WritePress
  ) => void | Promise<void>;
}

/** An answer's, a decline's, a question back's or a reply's write as the surface that makes it
 *  reads it: the part of `useKeyedWrite`'s result these surfaces read, of the newest press, and
 *  what the surface reads of its subject's writes beside it (`SubjectWrites`, `drawnFor`). */
export interface OutstandingAnswerWrite<TVariables> extends SubjectWrites {
  readonly error: Error | null;
  readonly isError: boolean;
  readonly isPending: boolean;
  readonly isSuccess: boolean;
  /** The method of the newest press's request where the reader stopped it, else undefined. */
  readonly method: WriteMethod | undefined;
  readonly mutate: (variables: TVariables) => void;
  readonly reset: () => void;
  readonly retry: () => void;
  /** When the newest press was made, or 0 before any press. */
  readonly submittedAt: number;
  readonly variables: TVariables | undefined;
}

/**
 * What an answer, a decline, a question back or a reply is written with, by a surface's own write
 * and by an Inbox's alike, around what the surface writes it with (`surfaceOf`, for each press).
 * A write that takes its ask's row out of the Inbox's read (`removesRow`: an answer, a decline)
 * takes it out the moment it goes, puts it back where the server refuses it, and holds the
 * Inbox's reads until Dispatch has taken it (`holds`: its answer, or the ask's `ask.answered` or
 * `ask.resolved` event, and at most `SEND_DEADLINE_MS`): one asked before could be answered with
 * the row still in it. The Inbox lists the asks other people open, so the hold ends on the event
 * rather than wait out an answer that is late. A write that leaves the row alone - a change to a
 * recorded answer, a question back, a reply, and an Inbox Send, whose row the Inbox's read after
 * it takes away for an answer and keeps for a reply - takes nothing out and holds no read. Every
 * write of these reads the reader's ask counts again once it settles (`myAsksKey`): an answer, a
 * decline or a question back moves whose turn the ask is, which the Inbox number counts, and the
 * counts hold no row to take out at once. The write is inline: the surface shows a refusal itself,
 * over what the reader wrote, so the shell's indicator carries the write only while it is out.
 * Each press keeps the press it began under (`pressOfWrite`), which its landing hands on.
 */
function outstandingAnswerWrite<TData, TVariables extends AskPress>(
  queryClient: QueryClient,
  surfaceOf: (press: TVariables) => OutstandingAnswerWriteOptions<TData, TVariables>
): KeyedWriteOptions<TData, TVariables, AnswerAttempt> {
  const removes = (press: TVariables) => surfaceOf(press).removesRow?.(press) ?? true;
  return {
    holds: (press) => ({
      endsOn: askWritten(press.ask.id, ["ask.answered", "ask.resolved"]),
      keys: removes(press) ? [inboxQuery().queryKey] : [],
    }),
    inline: true,
    mutationKey: OUTSTANDING_ANSWER_KEY,
    label: (press) => surfaceOf(press).label(press),
    made: (press) => surfaceOf(press).made,
    refreshesUnanswered: (press) => surfaceOf(press).refreshesUnanswered?.(press) ?? false,
    // Made from its request, so the store keeps it from the press, and the subject of the
    // surface that made it (`answer:<ask id>`, ...): a reload that ends it without Dispatch's
    // verdict leaves it for the surface drawn for that subject to take up (`drawnFor`).
    request: (press) => surfaceOf(press).request(press),
    subject: (press) => surfaceOf(press).subject?.(press),
    target: () => undefined,
    // Each attempt is the attempt of the press's surface where that surface wraps its request (an
    // answer's, which registers its press for its timing), and sends the request as it is where
    // it does not: the Inbox's writes of one kind hold presses of surfaces of either sort.
    write: (press, bounds) => {
      const surface = surfaceOf(press);
      return surface.write === undefined
        ? api.send(surface.request(press), bounds)
        : surface.write(press, bounds);
    },
    onMutate: async (press) => {
      const focus = pressOfWrite();
      surfaceOf(press).onPress?.(press);
      if (!removes(press)) return { before: undefined, focus };
      await queryClient.cancelQueries({ queryKey: inboxQuery().queryKey });
      const rows = queryClient.getQueryData<InboxRow[]>(inboxQuery().queryKey);
      queryClient.setQueryData<InboxRow[]>(inboxQuery().queryKey, (current) =>
        current?.filter((row) => row.id !== press.ask.id)
      );
      return { before: { rows }, focus };
    },
    onError: (error, press, attempt) => {
      const before = attempt?.before;
      if (before !== undefined) {
        queryClient.setQueryData(inboxQuery().queryKey, before.rows);
        void queryClient.invalidateQueries({ queryKey: inboxQuery().queryKey });
      }
      surfaceOf(press).onError?.(error, press, before);
    },
    onSettled: (_data, _error, press) => {
      void queryClient.invalidateQueries({ queryKey: myAsksKey });
      surfaceOf(press).onSettled?.();
    },
    // The press's own record keeps when it landed, so a list read before then is known to hold
    // the ask as it stood before the answer (`useAsksTakenOut`).
    onSuccess: (data, press, attempt) => {
      if (attempt.before !== undefined) attempt.before.landedAt = Date.now();
      return surfaceOf(press).onSuccess?.(data, press, attempt.focus);
    },
  };
}

/** What a press of one of these writes is written with, as the surface it belongs to last drew it
 *  (`OutstandingAnswerWriteOptions`): a ref the surface keeps current. The Inbox's writes hold
 *  presses of every surface of one kind, each of its own variables, so they hold this without
 *  them. */
export type PressSurface = RefObject<OutstandingAnswerWriteOptions<unknown, AskPress>>;

/** What the newest write of one kind of one ask in an Inbox is doing, as every surface drawn for
 *  the ask and the ask's row show it. What a surface reads of its own subject beside it is the
 *  surface's (`useInboxAnswerWrite`). */
export type OutstandingAnswerShown = Omit<
  OutstandingAnswerWrite<AskPress>,
  "mutate" | "reset" | "retry" | keyof SubjectWrites
> & {
  readonly scope: string | undefined;
  /** The newest attempt's order across the Inbox's write kinds, including retries of its values. */
  readonly order: number | undefined;
};

/** Every write of one kind the reader makes from a card in one Inbox - its answers, its declines,
 *  its questions back or its replies (`useOutstandingAnswerWrites`). */
export interface OutstandingAnswerWrites {
  /** Draws `surface` for `askId` until the returned function is called: a press of the ask that
   *  lands or is refused while its own surface is gone is the drawn surface's to show. */
  readonly draw: (askId: string, surface: PressSurface) => () => void;
  /** Lets go of the newest press of `askId` once Dispatch has decided it. */
  readonly forget: (askId: string) => void;
  /** The newest press of `askId`. Every surface drawn for the ask shows this one write. */
  readonly of: (askId: string) => OutstandingAnswerShown;
  /** The asks whose write is out. The Inbox keeps each one's row where the reader saw it, if it
   *  drew one (`heldRow`). An Inbox Answer or Reply follows the live read during its write only
   *  while the reading pane or view keeps that row's form (`useInboxOwnSend`). A refused or
   *  stopped write holds nothing, but the reader's focus or pointer can still keep its row. */
  readonly out: ReadonlySet<string>;
  /** Whether the write pressed under `key` is a press of these writes (`AskWrites.owns`). */
  readonly owns: (key: string) => boolean;
  /** Dispatch's refusals of a surface's own Retry of a kept write of this kind, held by ask
   *  (`AskWrites.retries`), which each ask's row says the newest of while the reading column
   *  shows another row (`AskShortRow`, `ThreadShortRow`). */
  readonly retries: AskRetryRefusals;
  /** Whether `surface` made, or last retried, the newest press of `askId`: the one surface drawn
   *  for the ask whose late state of that press is its own (`useInboxSubject`). */
  readonly pressedBy: (askId: string, surface: PressSurface) => boolean;
  /** Makes `press` for `surface`. */
  readonly press: (press: AskPress, surface: PressSurface) => void;
  /** Makes the failed press of `askId` again, for `surface`. */
  readonly retry: (askId: string, surface: PressSurface) => void;
}

/**
 * Every write of one kind the reader makes from a card in one Inbox - its answers, its declines,
 * its questions back or its replies - held by ask in the Inbox's own state (`useAskWrites`), as
 * each row's snooze is. An answer or a decline takes the ask's row out of the Inbox's read the
 * moment it goes, and a question back hands the ask's turn to the asker, which a read of the
 * Inbox can show before Dispatch has answered the write. The card that pressed can go before the
 * server answers: the reading column's card goes whenever the reader moves the selection. So the
 * Inbox keeps the row where the reader saw it while the write is out, and the write and its
 * refusal outlive the card: the card drawn for the ask again shows them, with its Retry, and the
 * ask's row says what the write is doing (`AskShortRow`, and for a reply the row of the ask's
 * thread, `ThreadShortRow`).
 *
 * A press is written, and its landing or refusal handled, with the options of a surface
 * (`PressSurface`): the surface that made or last retried it, while that surface is drawn for
 * its ask; else a surface of the same scope drawn for its ask (`draw`), so that card's state
 * follows the write; else the surface that made or last retried it, as it last drew, whose callbacks
 * then change only what outlives it - a draft, a read.
 *
 * A landed press stays only while a surface is drawn for its ask, which reads its landing
 * (`isSuccess`, `submittedAt`). One that lands with none drawn is let go of as it lands, and one
 * kept is let go of once the last surface drawn for its ask goes.
 */
export function useOutstandingAnswerWrites(): OutstandingAnswerWrites {
  const queryClient = useQueryClient();
  // The surface that made or last retried each press, the surfaces drawn for each ask, and the
  // newest press of each ask whose hold on the column (`outstanding`) is still on.
  const [made] = useState(() => new WeakMap<AskPress, PressSurface>());
  const [drawn] = useState(() => new Map<string, Set<PressSurface>>());
  const [held] = useState(() => new Map<string, AskPress>());
  const surfaceOf = (press: AskPress): OutstandingAnswerWriteOptions<unknown, AskPress> => {
    const maker = made.get(press);
    if (maker === undefined) {
      throw new Error("An ask write was pressed with no surface to write it");
    }
    const options = maker.current;
    const shown = drawn.get(press.ask.id);
    if (shown?.has(maker)) return options;
    if (shown !== undefined) {
      for (const surface of shown) {
        if (surface.current.scope === options.scope) return surface.current;
      }
    }
    return options;
  };
  const answerWrite = outstandingAnswerWrite(queryClient, surfaceOf);
  const writes = useAskWrites<unknown, AskPress, AnswerAttempt>(
    pressAsk,
    {
      ...answerWrite,
      // The column lets go of the ask as its newest press lands: Dispatch has decided it. A press
      // a newer one has taken the place of leaves the hold to that one.
      onSuccess: (data, press, result, context) => {
        if (held.get(press.ask.id) === press) {
          held.delete(press.ask.id);
          outstanding.delete(press.ask.id);
        }
        return answerWrite.onSuccess?.(data, press, result, context);
      },
    },
    (askId) => drawn.has(askId)
  );
  const { forgetLanded } = writes;
  const draw = useCallback(
    (askId: string, surface: PressSurface) => {
      drawn.set(askId, (drawn.get(askId) ?? new Set()).add(surface));
      return () => {
        const surfaces = drawn.get(askId);
        surfaces?.delete(surface);
        if (surfaces?.size !== 0) return;
        drawn.delete(askId);
        forgetLanded(askId);
      };
    },
    [drawn, forgetLanded]
  );
  return useMemo(
    () => ({
      draw,
      // The column lets go of the ask as the card lets go of the write, which is once Dispatch
      // has decided it and the card has shown what it decided (`outstanding`). A press that is
      // out stays, in the store and in the column's hold alike: it is Dispatch's to decide.
      forget: (askId: string) => {
        if (writes.newest.get(askId)?.state !== "out") {
          held.delete(askId);
          outstanding.delete(askId);
        }
        writes.forget(askId);
      },
      of: (askId: string): OutstandingAnswerShown => {
        const entry = writes.newest.get(askId);
        const failure = entry?.state === "failed" ? entry.failure : undefined;
        return {
          error: failure ?? null,
          isError: failure !== undefined,
          isPending: entry?.state === "out",
          isSuccess: entry?.state === "landed",
          // The method of the stopped press's own request, which its surface builds.
          method:
            failure instanceof SendStoppedError && entry !== undefined
              ? made.get(entry.press)?.current.request(entry.press).method
              : undefined,
          scope: entry === undefined ? undefined : made.get(entry.press)?.current.scope,
          order: entry?.order,
          submittedAt: entry?.at ?? 0,
          variables: entry?.press,
        };
      },
      out: writes.out,
      owns: writes.owns,
      pressedBy: (askId: string, surface: PressSurface) => {
        const entry = writes.newest.get(askId);
        return entry !== undefined && made.get(entry.press) === surface;
      },
      press: (press: AskPress, surface: PressSurface) => {
        made.set(press, surface);
        // Held here, as the write goes: the column reads this in the commit the write's own
        // optimistic update drops the ask's row (`outstanding`).
        held.set(press.ask.id, press);
        outstanding.add(press.ask.id);
        writes.press(press);
      },
      retries: writes.retries,
      retry: (askId: string, surface: PressSurface) => {
        const entry = writes.newest.get(askId);
        // Only a failed press is made again (`writes.retry`): with none, nothing goes out, and
        // nothing holds the column on the ask.
        if (entry?.state !== "failed") return;
        if (made.get(entry.press)?.current.scope === surface.current.scope) {
          made.set(entry.press, surface);
        }
        held.set(askId, entry.press);
        outstanding.add(askId);
        writes.retry(askId);
      },
    }),
    [draw, held, made, writes]
  );
}

/** Whether a press of the reader's has taken `askId` out of a list of the reader's open asks
 *  answered at `listedAt` (`useAsksTakenOut`). */
export type AskTakenOut = (askId: string, listedAt: number) => boolean;

/** One press that took its ask out of the Inbox's read, and when it landed: undefined while it is
 *  still out. */
interface TakenOutPress {
  readonly askId: string;
  readonly landedAt: number | undefined;
}

/**
 * The test (`AskTakenOut`) of whether a press of the reader's has taken an ask out of the Inbox's
 * read - an answer, a decline (`outstandingAnswerWrite`) - for a surface that lists the reader's
 * open asks from another read, as the margin's Needs you does from its owner's list, answered at
 * `listedAt`. The ask is out while its press is out, and after it lands until that read has
 * answered again (a `listedAt` after the landing), as the Inbox's read is held until Dispatch has
 * taken the press. Of two presses of one ask, one still out decides, else the latest landing. A
 * press that took nothing out kept no rows (`AnswerAttempt.before`), so it is not one of them.
 */
export function useAsksTakenOut(): AskTakenOut {
  const presses = useMutationState({
    filters: {
      exact: true,
      mutationKey: OUTSTANDING_ANSWER_KEY,
      predicate: ({ state }) => state.status === "pending" || state.status === "success",
    },
    select: ({ state }): TakenOutPress | undefined => {
      const before = (state.context as AnswerAttempt | undefined)?.before;
      const press = state.variables as KeyedPress<AskPress> | undefined;
      if (before === undefined || press === undefined) return undefined;
      return {
        askId: press.variables.ask.id,
        landedAt: state.status === "success" ? (before.landedAt ?? 0) : undefined,
      };
    },
  });
  // `useMutationState` hands back the array it held while every press reads as it did, so the
  // test is made again only when a press starts, lands or goes.
  return useMemo<AskTakenOut>(() => {
    const landings = new Map<string, number | undefined>();
    for (const press of presses) {
      if (press === undefined) continue;
      const held = landings.get(press.askId);
      if (!landings.has(press.askId)) landings.set(press.askId, press.landedAt);
      else if (held !== undefined && (press.landedAt === undefined || press.landedAt > held)) {
        landings.set(press.askId, press.landedAt);
      }
    }
    return (askId, listedAt) => {
      if (!landings.has(askId)) return false;
      const landed = landings.get(askId);
      return landed === undefined || landed >= listedAt;
    };
  }, [presses]);
}

/** The reader's answers in the Inbox around a card (`useOutstandingAnswerWrites`). Each Inbox
 *  provides its own; with no provider a card makes its own write. */
export const AskAnswerWritesContext = createContext<OutstandingAnswerWrites | undefined>(undefined);

/** The reader's declines in the Inbox around a card, as `AskAnswerWritesContext` is for answers. */
export const AskDeclineWritesContext = createContext<OutstandingAnswerWrites | undefined>(
  undefined
);

/** The reader's questions back in the Inbox around a card (**Ask back**, **Ask back instead**), as
 *  `AskAnswerWritesContext` is for answers. */
export const AskClarificationWritesContext = createContext<OutstandingAnswerWrites | undefined>(
  undefined
);

/** The reader's replies under a settled ask in the Inbox around a reply composer
 *  (`AskReplyComposer`), as `AskAnswerWritesContext` is for answers. */
export const AskReplyWritesContext = createContext<OutstandingAnswerWrites | undefined>(undefined);

/**
 * A surface's own answer, decline or question back, made outside an Inbox - the issue page's
 * Conversation, a document's margin and its ask block, the Answers page: an answer or a decline
 * takes the ask's row out of the Inbox's read the moment it goes and puts it back where the
 * server refuses it (`outstandingAnswerWrite`). It lives as long as the surface: nothing there
 * takes the row out from under it. It reads the writes of the subject it is drawn for
 * (`drawnFor`) beside its own presses, as `useKeyedWrite` does.
 */
export function useOwnAnswerWrite<TData, TVariables extends AskPress>(
  options: OutstandingAnswerWriteOptions<TData, TVariables>
): OutstandingAnswerWrite<TVariables> {
  return useKeyedWrite({
    ...outstandingAnswerWrite(useQueryClient(), () => options),
    drawnFor: options.drawnFor,
    onKeptError: options.onKeptError,
    onKeptSuccess: options.onKeptSuccess,
  });
}

/**
 * The Inbox's write of one kind of `askId` as a surface drawn for that ask shows it, from the
 * writes of that kind (`inbox`) the Inbox provides; undefined outside an Inbox, where `inbox` is
 * undefined.
 *
 * The Inbox's write is reached through the context it provides, since the card can be the
 * document's own - a question written as a decision block, drawn by `ProofDocument` - which
 * takes no prop of the Inbox's. The surface shows the newest press of the ask it is drawn for,
 * whichever surface made it, and makes its own presses with `options`. The Inbox holds the row
 * from the reader's own press, in that press's commit, so the commit the removal makes still
 * draws the row; and a card drawn for the ask after the reader moved away shows the write's
 * `…ing`, or its refusal and its Retry. Beside it the surface reads the writes of the subject it
 * is drawn for (`drawnFor`) that no press of the Inbox's made: one a reload kept, with its Retry
 * and Discard, and with Dispatch's refusal of a surface's own Retry of it where the Inbox holds
 * one for the subject (`AskRetryRefusals`), or one out that holds the surface
 * (`useInboxSubject`).
 */
export function useInboxAnswerWrite<TData, TVariables extends AskPress>(
  inbox: OutstandingAnswerWrites | undefined,
  askId: string,
  options: OutstandingAnswerWriteOptions<TData, TVariables>
): OutstandingAnswerWrite<TVariables> | undefined {
  // Every surface reads the ask's write state. Only a surface of the press's own scope
  // reads its variables, which have that scope's type.
  const erased = options as unknown as OutstandingAnswerWriteOptions<unknown, AskPress>;
  const surface = useRef(erased);
  useLayoutEffect(() => {
    surface.current = erased;
  });
  const draw = inbox?.draw;
  useLayoutEffect(() => draw?.(askId, surface), [askId, draw]);
  // Outside an Inbox the surface's own write reads its subject (`useOwnAnswerWrite`). Inside one,
  // the late state of the ask's write is this surface's own only where this surface pressed it.
  const subject = useInboxSubject<TData>(
    inbox ?? NO_INBOX,
    askId,
    {
      drawnFor: inbox === undefined ? undefined : options.drawnFor,
      onKeptError: options.onKeptError,
      onKeptSuccess: options.onKeptSuccess,
    },
    inbox?.pressedBy(askId, surface) ?? false
  );
  if (inbox === undefined) return undefined;
  const { scope, variables, ...shown } = inbox.of(askId);
  return {
    ...shown,
    ...subject,
    mutate: (variables) => inbox.press(variables, surface),
    reset: () => inbox.forget(askId),
    retry: () => inbox.retry(askId, surface),
    variables: scope === options.scope ? (variables as TVariables | undefined) : undefined,
  };
}

/**
 * The reader's own answer, or question back, to an ask, inside an Inbox and outside it alike: the
 * Inbox's write of `askId` of the kind `context` provides, where the card is drawn under one
 * (`useInboxAnswerWrite`), else the card's own (`useOwnAnswerWrite`). The answer form builds
 * `options` from its own state inside `useAskAnswerForm`, which `AskCard` calls at its top, so
 * the form cannot pick one of the two by the component it draws, as `DeclineControl` does. It
 * makes its own write inside an Inbox too, and that write makes no press there, so it reads
 * nothing of the subject either: the Inbox's write is the one the surface reads it beside.
 */
export function useOutstandingAnswerWrite<TData, TVariables extends AskPress>(
  context: Context<OutstandingAnswerWrites | undefined>,
  askId: string,
  options: OutstandingAnswerWriteOptions<TData, TVariables>
): OutstandingAnswerWrite<TVariables> {
  const inbox = useContext(context);
  const own = useOwnAnswerWrite(
    inbox === undefined ? options : { ...options, drawnFor: undefined }
  );
  return useInboxAnswerWrite(inbox, askId, options) ?? own;
}
