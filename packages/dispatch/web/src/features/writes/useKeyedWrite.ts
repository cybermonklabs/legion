import {
  type DefaultError,
  type MutateOptions,
  type MutationFunctionContext,
  type UseMutateAsyncFunction,
  type UseMutateFunction,
  type UseMutationOptions,
  type UseMutationResult,
  useMutation,
} from "@tanstack/react-query";
import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import {
  apiErrorMessage,
  NETWORK_ERROR_MESSAGE,
  type WriteBounds,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import { type EndReadHold, holdBackReads, type ReadHold } from "../../api/query-client";
import { pressOfWrite, pressWriteOut, type WritePress } from "../../components/focus-place";
import { newSendKey } from "../../lib/send-key";
import {
  refusedByDispatch,
  retriesUnderItsKey,
  SendStoppedError,
  stoppedWriteNote,
} from "./keyed-write";
import type { WritePick } from "./write-groups";
import {
  endingLeftOpen,
  isLive,
  plainWrite,
  useWriteSelection,
  useWrites,
  type Write,
  type WriteKind,
} from "./write-store";

/** A write a surface makes for the reader: `useMutation`'s options, but for `mutationFn`, which
 *  the write path makes from `write` or `request` and `label`. Its data is Dispatch's answer, or
 *  `null` for a write Dispatch made and has no answer to give for (`409 KEY_COMMITTED`, or a
 *  replay of an answer it did not keep): a landing all the same, which `onSuccess` handles - a
 *  create form lets go of its draft and says what was made (`LandedWithoutAnswer`) rather than
 *  opening it. */
export type KeyedWriteOptions<TData, TVariables, TContext, D = null, K = D> = Omit<
  UseMutationOptions<TData | null, DefaultError, TVariables, TContext>,
  "mutationFn" | "networkMode" | "onSuccess"
> & {
  /** What the shell's pending-writes indicator names this write, in the reader's words. */
  readonly label: (variables: TVariables) => string;
  /** What the write does once it lands, in the reader's words (`WriteSpec.made`): what the
   *  shell's rows say it may have been once it ends without Dispatch's verdict. Left out,
   *  `saved`. A function names it per press, for one hook whose presses are made for surfaces
   *  that say it in words of their own (an Inbox's answers, `outstanding-answers.ts`). */
  readonly made?: string | ((variables: TVariables) => string | undefined);
  /** Whether this surface shows a refusal itself (a form the reader is in front of): the
   *  indicator then shows the write only while it is out. A function decides it per write, from
   *  its variables and the refusal, when Dispatch refuses it. */
  readonly inline?: boolean | ((variables: TVariables, refusal: Error) => boolean);
  /** An upload's file, kept across a reload with the write. */
  readonly file?: (variables: TVariables) => File | undefined;
  /** Whether the write ends the person's session (a sign-out): a lapse of that session lands it
   *  rather than holding it for the next sign-in (`WriteSpec.endsWithSession`). */
  readonly endsWithSession?: boolean;
  /** The issue the write changes where its request's path does not name it
   *  (`WriteSpec.issue`). */
  readonly issue?: string;
  /** The queries this write's optimistic value stands in, whose reads that start from the press
   *  wait while it is out (`holdBackReads`): until its answer or its refusal is in, its own live
   *  event says Dispatch took it (`ReadHold.endsOn`), or `SEND_DEADLINE_MS` has passed. The press's
   *  `onMutate` writes that value, and its `onSuccess` or `onError` puts the answer or the
   *  rollback in its place before the hold ends. A write of queries other people write names its
   *  event, or holds nothing. */
  readonly holds?: (variables: TVariables) => ReadHold;
  /** A press whose onSuccess refreshes its own queries even when Dispatch kept no answer. */
  readonly refreshesUnanswered?: (variables: TVariables) => boolean;
  readonly onSuccess?: (
    data: TData | null,
    variables: TVariables,
    result: TContext,
    context: MutationFunctionContext
  ) => unknown;
  /** The read that draws what a press of this write changed, which the surface would otherwise
   *  start at its landing (`onSuccess`): the hook starts it as the press lands, after `onSuccess`,
   *  and also as the press ends leaving open whether it was made (`endingLeftOpen`), where nothing
   *  else draws it in time. The press counts as out until that read ends, failed or not, so its
   *  press stays the reader's through it (`outUntilSettled`). */
  readonly reread?: (variables: TVariables) => Promise<unknown>;
  /** `false` for a write that goes under no key whatever its method (`WriteSpec.keyed`). */
  readonly keyed?: false;
  /** Names the surface subject each press belongs to (`WriteSpec.subject`), such as
   *  `answer:<ask id>`, kept with the write across a reload so a surface drawn for that subject
   *  takes it up again (`drawnFor`, `kept`); `undefined` for a press of no subject. */
  readonly subject?: (variables: TVariables) => string | undefined;
} & SubjectWriteOptions<TData> &
  KeyedWriteMade<TData, TVariables> &
  KeyedWriteKind<TVariables, D, K>;

/** What a surface drawn for a subject reads of that subject's writes beside its own presses
 *  (`useSubjectWrites`), and what it is told of them. */
export interface SubjectWriteOptions<TData> {
  /** The subject this surface is drawn for now: while set, the hook reads the newest kept write
   *  of that subject from the store that this instance did not press and that ended without
   *  Dispatch's verdict (`SendStoppedError`). Every surface drawn for the subject shows it as
   *  plain text (no `alert` or `status` role) with Retry and Discard, acting on the one write
   *  under its one key, and Pending changes shows it too; it becomes an `alert` (`kept.alert`)
   *  only on the surface whose own `kept.retry()` ended stopped in this page. Where Dispatch
   *  refused that Retry there, that surface alone goes on showing the write, as an `alert`
   *  (`KeptSurfaceWrite.refused`); under a host that holds such refusals (`KeptRetryHold`, the
   *  Inbox's), every surface drawn for the subject shows the held refusal, and it is an `alert`
   *  only where the hold announces it (`HeldRetryRefusal.alert`). */
  readonly drawnFor?: string;
  /** Called when a write of `drawnFor` that this hook instance did not press lands while this
   *  surface is still drawn for that subject - after `kept.retry()`, a reload's resume, Pending
   *  changes' Retry, or another surface's press or Retry - so every mounted surface of that
   *  subject shows the outcome (even if hidden while the write was out).
   *  `body` is the body of the request `kept.retry()` made again (`KeptSurfaceWrite.body`), which
   *  a surface reads the reader's own words back from where Dispatch's answer gives none;
   *  `undefined` for writes this surface did not retry itself. */
  readonly onKeptSuccess?: (data: TData | null, write: Write, body?: unknown) => void;
  /** Called when a kept write of `drawnFor` that this hook retried via `kept.retry()` is refused
   *  by Dispatch while still drawn for that subject (not a `SendStoppedError`, which shows as
   *  `kept` again with `alert: true`). Under a host's hold (`KeptRetryHold`) it is also called on
   *  a surface that did not press that Retry: where the surface that pressed it is no longer
   *  drawn for the subject when the refusal arrives, the hold calls it on a surface drawn for the
   *  subject outside its ask's row (`KeptRetrySurface.inRow`), including the ask's head or card
   *  drawn again for it, in the pressing surface's place. The surface says that refusal as its one
   *  `alert`. Outside a host's hold the store lets the refused write go first
   *  (`Writes.supersede`), so Pending changes never says it a second time. Under one the store
   *  keeps it, Pending changes names it with no `alert` role, and the hold keeps the refusal for
   *  every surface drawn for the subject after this one, as plain text. It answers `true` where
   *  the surface keeps the refusal in a store of its own that outlives it (a form refusal,
   *  `setFormRefusal`): the hold then holds nothing of it, and the store lets the write go as it
   *  does outside a hold. A surface that names no `onKeptError` says the refusal in its kept note
   *  instead (`KeptSurfaceWrite.refused`), and the row stays in Pending changes. */
  // biome-ignore lint/suspicious/noConfusingVoidType: a surface that keeps no refusal in a store of its own hands a callback that answers nothing, which stays valid and reads as no `true`
  readonly onKeptError?: (error: Error, write: Write) => boolean | void;
}

/** A surface drawn for a subject under a host that holds Dispatch's refusals of the surfaces'
 *  own Retries (`KeptRetryHold`): whether it is drawn in its ask's short row beside the reading
 *  column rather than in the column, and what it is told of such a refusal, as it draws now
 *  (`SubjectWriteOptions.onKeptError`). */
export interface KeptRetrySurface {
  readonly inRow: boolean;
  readonly onKeptError: () => SubjectWriteOptions<unknown>["onKeptError"];
}

/** Dispatch's refusal of a surface's own Retry of a kept write as a host holds it
 *  (`KeptRetryHold.refusalOf`), with where it is an `alert` now: on the surface the hold chose to
 *  say it when it arrived - the surface whose Retry it refused, where that one was still drawn for
 *  its subject, else a surface drawn for the subject outside its ask's row
 *  (`KeptRetrySurface.inRow`) - on its ask's row (`"row"`) where no such surface was drawn, and
 *  nowhere (`undefined`) once that place has said it, or where the surface said it itself
 *  (`SubjectWriteOptions.onKeptError`). Every other display of it is plain text. */
export interface HeldRetryRefusal extends RefusedRetry {
  readonly alert: KeptRetrySurface | "row" | undefined;
}

/**
 * A host's hold on Dispatch's refusals of the own Retries (`kept.retry()`) that the surfaces
 * drawn under it press, by subject: the Inbox's, one for each kind of its ask writes
 * (`useAskWrites`), which outlives the reading column's head and card. The hold, not the
 * surface, hears the refusal: it tells the `onKeptError` of one surface drawn for the subject
 * (`draw`) - the surface that pressed the Retry, where that one is still drawn, else a surface
 * drawn outside its ask's row (`KeptRetrySurface.inRow`) - and holds the refusal while the store
 * holds the write refused with it, so every surface drawn for the subject later shows the write
 * with that refusal, as plain text, with its Retry and Discard.
 */
export interface KeptRetryHold {
  /** Draws `surface` for `subject` until the returned function is called. */
  readonly draw: (subject: string, surface: KeptRetrySurface) => () => void;
  /** Follows `surface`'s own Retry of the kept write `id` of `subject`, kept under `refusal`,
   *  until Dispatch decides it. */
  readonly retried: (
    id: number,
    subject: string,
    refusal: SendStoppedError,
    surface: KeptRetrySurface
  ) => void;
  /** The refusal held for `subject`: the same object until it changes. */
  readonly refusalOf: (subject: string) => HeldRetryRefusal | undefined;
  /** Tells `listener` each time what `refusalOf` answers may have changed. */
  readonly subscribe: (listener: () => void) => () => void;
}

/** The hold a surface drawn under a host reads its subject's refused Retries from
 *  (`KeptRetryHold`), and whether that surface is drawn in its ask's row
 *  (`KeptRetrySurface.inRow`). */
export interface SurfaceHold {
  readonly inRow: boolean;
  readonly retries: KeptRetryHold;
}

/** What a surface drawn under no host's hold subscribes to for its held refusals: nothing, by
 *  one function, so `useSyncExternalStore` keeps its subscription (`useSubjectWrites`). */
const NO_HOLD = (): (() => void) => () => undefined;

/** The kind of write each press is (`WriteKind`), with its record made from the press's
 *  variables: what the store keeps of it beyond its request, and what its kind reads - the
 *  reader's own text, say, which a surface keeps when Dispatch refuses it. Left out, a plain
 *  write with no record (`plainWrite`). */
export type KeyedWriteKind<TVariables, D, K> =
  | { readonly kind?: undefined; readonly detail?: undefined }
  | { readonly kind: WriteKind<D, K>; readonly detail: (variables: TVariables) => D };

/** How a write is made: by an attempt of its own (`write`, under the bounds the store gives it:
 *  its key, its login and its deadline), with the `method` of the request it makes, which the
 *  write names because no attempt says it until it goes out (`WriteSpec.method`); or, on a line,
 *  from its request, sent as it is or by the surface's attempt that wraps it (`write`). Writes to
 *  one target - one issue's fields - go out in press order, so an older one never lands after a
 *  newer one; each names the request its client method's builder makes (`issuePatchRequest`),
 *  which is what goes out (`api.send`, or the attempt that wraps it, which must make it) and what
 *  a write waiting its turn is kept as for a reload, so the two can never differ, and nothing of
 *  it runs until its turn comes (`WriteSpec.request`). */
export type KeyedWriteMade<TData, TVariables> =
  | {
      readonly write: (variables: TVariables, bounds: WriteBounds) => Promise<TData>;
      /** The method of the request `write` makes, or, where a press's variables decide it, the
       *  method of that press's. */
      readonly method: WriteMethod | ((variables: TVariables) => WriteMethod);
      readonly target?: undefined;
      readonly request?: undefined;
    }
  | {
      /** The attempt that makes `request` where the surface wraps it, in place of
       *  `api.send(request)`: it must make that same request (`WriteSpec.write`). */
      readonly write?: (variables: TVariables, bounds: WriteBounds) => Promise<TData>;
      readonly method?: undefined;
      readonly target: (variables: TVariables) => string | undefined;
      readonly request: (variables: TVariables) => WriteRequest<TData>;
    };

/** A press Dispatch made and had no answer to give for: its variables, and when it landed. */
export interface UnansweredLanding<TVariables> {
  readonly variables: TVariables;
  readonly at: number;
}

/** The late state of the hook's newest press, or of a kept write of its subject that is out (a
 *  retried one, a reload's resume, or another surface's write), once it is past `SEND_DEADLINE_MS`
 *  and still being tried: `stopping` is true once the reader pressed Stop trying and while its
 *  in-flight attempt is still out, and `live` is true only when this surface's own press or own
 *  `kept.retry()` went late (so only that surface takes `role="status"`). */
export interface LateWrite {
  readonly live: boolean;
  readonly stopping: boolean;
}

/** A refused write of `drawnFor` that this hook instance did not press and that ended without
 *  Dispatch's verdict (`SendStoppedError`: stopped, interrupted, key spent), read straight from
 *  the store by every surface drawn for `drawnFor`, or one whose own Retry Dispatch refused
 *  (`refused`): the one this surface pressed, or, under a host's hold (`KeptRetryHold`), the one
 *  the hold holds for the subject. Shown as plain text, or as an `alert` where `alert` says. The
 *  surface never claims it: Pending changes shows the same write, and every surface acts on the
 *  one write under its one key. */
export interface KeptSurfaceWrite {
  /** Whether this note should carry `role="alert"`: `true` after this surface's own
   *  `kept.retry()` ended stopped in this page, `false` at load or after another surface's act.
   *  A refused one (`refused`) is an `alert` outside a host's hold only on the surface whose own
   *  Retry Dispatch refused, in this page. Under a host's hold it is an `alert` only where the
   *  hold announces it (`HeldRetryRefusal.alert`): on the surface the hold chose to say it when the
   *  refusal arrived - the one that pressed that Retry, where it was still drawn, else one drawn
   *  for the subject outside the ask's row (`KeptRetrySurface.inRow`) that did not press it - or,
   *  where no such surface was drawn, on a surface drawn in the ask's row; once that place has
   *  said it, nowhere. */
  readonly alert: boolean;
  readonly id: number;
  /** The `SendStoppedError` the write ended with, which says what it may have done and what its
   *  Retry does. Where `refused` is set, it is the one the write had when the refused Retry was
   *  pressed, which picks the line and controls the surface draws; the Retry then goes under a
   *  new key, as `refused` says. */
  readonly refusal: SendStoppedError;
  /** Dispatch's refusal of a surface's own `kept.retry()`. Outside a host's hold it is this
   *  surface's own Retry's, where the surface names no `onKeptError`: the surface where that
   *  Retry was pressed goes on showing the write, with the line and controls `refusal` gives it,
   *  and says this refusal there (`refusedRetryNote`, which `keptNote` gives) as its one `alert`;
   *  no other surface drawn for the subject shows the write. Under a host's hold
   *  (`KeptRetryHold`) it is the refusal the hold holds for the subject, which every surface
   *  drawn for the subject shows, an `alert` only as `alert` says. Either way the row of the write
   *  in Pending changes has no `alert` role, and it holds while the store holds the write refused
   *  with this very error: a Retry, which makes the write again under a new key and whose outcome
   *  is again the pressing surface's own, clears it, and so does a Discard. `undefined` for a write
   *  that ended without Dispatch's verdict. */
  readonly refused?: Error;
  readonly method: WriteMethod;
  /** The body of the request it was kept as (`Writes.requestOf`), which a surface reads the
   *  reader's own words back from; `undefined` where it names none. */
  readonly body: unknown;
  /** Makes this kept write again through `Writes.retry(id)` (under its own key while
   *  `retriesUnderItsKey` holds). */
  readonly retry: () => void;
  /** Drops this kept write through `Writes.discard(id)` while the store still holds it as the
   *  write this surface showed: the row `id`, still refused with the error this surface shows it
   *  under, `refused` where set and else `refusal`. Answers `true` where it dropped it, and
   *  `false`, dropping nothing, where the store holds it no more or it was made again since,
   *  whether that attempt is still out, Dispatch refused it or it ended stopped under a new
   *  refusal. */
  readonly discard: () => boolean;
}

/** A store row that ended without Dispatch's verdict (`SendStoppedError`: stopped, interrupted,
 *  key spent), as a surface shows one. */
type StoppedRow = Write & { readonly status: "refused"; readonly refusal: SendStoppedError };

function isStoppedRow(row: Write): row is StoppedRow {
  return row.status === "refused" && row.refusal instanceof SendStoppedError;
}

/** A kept write whose own Retry a surface pressed and Dispatch refused in this page, which a
 *  surface goes on showing (`KeptSurfaceWrite.refused`): the row `id`, the `SendStoppedError` it
 *  was kept under when that Retry was pressed, and Dispatch's refusal. */
export interface RefusedRetry {
  readonly id: number;
  readonly refusal: SendStoppedError;
  readonly refused: Error;
}

/** The `SendStoppedError` a surface shows `row` under as a kept write: its own, where it ended
 *  without Dispatch's verdict (`isStoppedRow`); where `row` is the write `refused` names and the
 *  store holds it refused with that very refusal, the one it was kept under; else `undefined`. */
function keptRefusal(row: Write, refused: RefusedRetry | undefined): SendStoppedError | undefined {
  if (row.status !== "refused") return undefined;
  if (row.refusal instanceof SendStoppedError) return row.refusal;
  if (refused === undefined || row.id !== refused.id) return undefined;
  return row.refusal === refused.refused ? refused.refusal : undefined;
}

/** The end of each press's hold on the reads it writes over (`KeyedWriteOptions.holds`), by the
 *  context TanStack makes for that press's run and hands to each of its callbacks. */
const pressHolds = new WeakMap<MutationFunctionContext, EndReadHold>();

/** Ends the hold of the press TanStack runs under `context`, if it keeps one still: `refused` is
 *  whether Dispatch refused the press with no earlier attempt of it that may have landed unseen,
 *  in any try of the press (`refusedByDispatch`), which then publishes no event for the hold to
 *  wait for. */
function endHold(context: MutationFunctionContext, refused = false): void {
  pressHolds.get(context)?.(refused ? 1 : 0);
  pressHolds.delete(context);
}

/** The press each press of a keyed write was made under (`pressOfWrite`), read as the reader made
 *  it, for the write the store makes of it (`WriteSpec.press`). */
const madeUnder = new WeakMap<object, WritePress>();

/** What keeps the press each press of a keyed write was made under live until TanStack settles it
 *  (`pressWriteOut`). TanStack waits for the read a surface's `onSuccess` or `onSettled` returns
 *  before it settles the press, so the write stays out, and its press the reader's, through that
 *  read too, past the write's end in the store (`pressFollowsWrite`); the press's bound counts
 *  from that settling. */
const outUntilSettled = new WeakMap<object, () => void>();

/** Notes the press armed now as the one `made` is made under (`madeUnder`), and keeps it live
 *  until TanStack settles `made` (`outUntilSettled`). */
function madeNow(made: object): void {
  const press = pressOfWrite();
  madeUnder.set(made, press);
  outUntilSettled.set(made, pressWriteOut(press));
}

/** One press of a keyed write: the variables it was made with and, out of a surface's reach, the
 *  key its attempts go out under, minted when the press was made. TanStack runs the write over
 *  these, so each key travels with its own press however many presses are out at once, and a
 *  surface that reads a keyed write in TanStack's mutation cache reads its presses' `variables`
 *  (`useProjectSettingWrite`). A press the reader stopped is handed back by `stopped` as this very
 *  object, which is its handle: the hook finds what it holds for a press by that object alone,
 *  never by the variables it carries. */
export interface KeyedPress<TVariables> {
  readonly variables: TVariables;
}

/** A press as the hook makes it and holds it. */
interface Press<TVariables> extends KeyedPress<TVariables> {
  readonly key: string;
}

/** `useMutation`'s result, with the one "made, but Dispatch lost its answer" state every create
 *  form shows (`LandedWithoutAnswer`): the last press that landed with `null`, until the next
 *  press starts or the form lets it go (`forgetUnanswered`, on an edit); and the Retry of a press
 *  the reader stopped, which the surface makes again (`retry`, `stopped`, `again`). The shell's
 *  pending writes can make a stopped press again or drop it too; once that lands or is dropped
 *  the hook lets the press go and, where it is the press the hook made last, clears its error,
 *  as `useKeyedWrite` says. */
export type KeyedWriteResult<TData, TVariables, TContext> = UseMutationResult<
  TData | null,
  DefaultError,
  TVariables,
  TContext
> & {
  readonly unanswered: UnansweredLanding<TVariables> | undefined;
  readonly forgetUnanswered: () => void;
  /** The surface's Retry of its newest press, the press its refusal is about. Where the reader
   *  stopped that press it is made again, under its key (`again`): it may have reached Dispatch,
   *  which answers a `POST` or a `PATCH` under that key with what it did there, and a `PUT` or a
   *  `DELETE`, which sends no key, is the same change made again. Where Dispatch refused it, the
   *  Retry is a new press of the same variables under a new key, since Dispatch would answer the
   *  old key with that refusal. Nothing where the hook has made no press. */
  readonly retry: () => void;
  /** The press the reader stopped that `wanted` picks out by its variables, or `undefined` where
   *  the hook holds no stopped press that is that one. The hook holds every press that ended
   *  stopped and has not been made again, landed by the shell's Retry or dropped by its Discard,
   *  newest first, each under the key its attempts went out under. More than one press of a hook
   *  can be out at once - a paste of several files is several presses - and the refusal a surface
   *  shows follows its newest press, which is not always the press the reader stopped last. So
   *  such a surface's Retry names the press its refusal is about, under `retriesUnderItsKey` of
   *  that refusal, and makes that press again (`again`). */
  readonly stopped: (
    wanted: (variables: TVariables) => boolean
  ) => KeyedPress<TVariables> | undefined;
  /** Makes `press`, which `stopped` handed back, again under its own key, and says whether it
   *  did. It leaves the presses the hook holds while it is out, and is held again, under the same
   *  key, if the reader stops it again. A press the hook does not hold - out again already, or
   *  decided - is not made, and `again` returns `false`. */
  readonly again: (press: KeyedPress<TVariables>) => boolean;
  /** The method of the newest press's request where the reader stopped that press, the press
   *  `retry` makes again, so a surface's sentence of that Retry reads it here rather than stating
   *  it a second time (`endedStopped`, `stoppedWriteNote`); `undefined` while the newest press did
   *  not end stopped. */
  readonly method: WriteMethod | undefined;
  /** Whether the write pressed under `key` is one of this hook's own presses, which it shows
   *  through its own state: a host that shows them on surfaces of their own reads each one's
   *  subject beside them with this (`useSubjectWrites`, `useAskWrites`). */
  readonly owns: (key: string) => boolean;
} & SubjectWrites;

/** What a surface drawn for a subject (`SubjectWriteOptions.drawnFor`) reads of that subject's
 *  writes in the store beside its own presses (`useSubjectWrites`). */
export interface SubjectWrites {
  /** Set while the newest press of `drawnFor` (when set) is past `SEND_DEADLINE_MS` and still
   *  being tried, or, where none is, any non-own write of `drawnFor` that is out (`keptPending`);
   *  `live` is `true` only for this surface's own press or own `kept.retry()`, and `false` for
   *  a resumed write or another surface's write; `undefined` otherwise. */
  readonly late: LateWrite | undefined;
  /** Stops trying the late write (`Writes.stop(id)`). No-op when `late` is `undefined`. */
  readonly stop: () => void;
  /** The newest refused write of `drawnFor` that this instance did not press and that ended
   *  without Dispatch's verdict (`SendStoppedError`), read straight from the store by every
   *  surface drawn for `drawnFor`, and shown by Pending changes too, or one whose own Retry
   *  Dispatch refused: the one this surface pressed, or the one a host's hold holds for the
   *  subject (`KeptSurfaceWrite.refused`); `undefined` when there is none or when the store holds
   *  no request for it. */
  readonly kept: KeptSurfaceWrite | undefined;
  /** Whether any write of `drawnFor` that this instance did not press is out in the store -
   *  waiting its turn, sending or late - whichever started it: a reload's resume, Retry in
   *  Pending changes, or another surface's press or Retry. Every surface drawn for the subject
   *  is then pending in all but name: one whose press would send the same words a second time
   *  under a new key holds its controls as it holds them for `isPending`, while one whose every
   *  press names a change of its own - the Inbox's Dismiss - reads none of it, and its press
   *  waits behind the kept write in their target's line. */
  readonly keptPending: boolean;
  /** The request of the kept write `keptPending` is of, as the store holds it
   *  (`Writes.requestOf`), which a surface reads which way that write goes from - a `DELETE`, or
   *  the moment a `PUT` saves; `undefined` while `keptPending` is `false`, and for a write the
   *  store holds no request of. */
  readonly keptPendingRequest: WriteRequest | undefined;
}

/** The presses a surface shows through its own state, which `useSubjectWrites` tells from every
 *  other write of the surface's subject: a hook's own (`useKeyedWrite`), or every press of an
 *  Inbox's writes of one kind, which each surface drawn for the press's ask shows as its own
 *  (`useAskWrites`). */
export interface OwnPresses {
  /** Whether the write pressed under `key` is one of them: the surface never shows it as kept,
   *  nor counts it in `keptPending`. */
  readonly owns: (key: string) => boolean;
  /** How the surface shows `row`, a late write of them of its subject: as its own live late state
   *  (`true`, `LateWrite.live`), the one press it made or retried that went late; as a late state
   *  that is not its own to announce (`false`), a press of them another surface made; or not at
   *  all (`undefined`). */
  readonly lateOf: (row: Write) => boolean | undefined;
  /** Names what `lateOf` answers, for the store's selection: it changes whenever that does. */
  readonly lateName: string;
  /** The writes `lateOf` answers for, as the store picks them (`WritePick`): what a surface drawn
   *  for no subject reads for its late state, beside the kept write it retried. Left out, every
   *  write past its deadline: the presses of an Inbox, which `owns` tells but cannot list. */
  readonly lateWrites?: readonly WritePick[];
}

/** Whether the newest press of `write` ended with the reader's stop: its `error` is then that
 *  `SendStoppedError`, and its `method` the method of that press's request. */
export function endedStopped<
  W extends { readonly error: unknown; readonly method: WriteMethod | undefined },
>(write: W): write is W & { readonly error: SendStoppedError; readonly method: WriteMethod } {
  return write.error instanceof SendStoppedError && write.method !== undefined;
}

/** The sentence a surface shows for its write where the reader stopped it, under the plain Retry
 *  the surface offers that makes that very press again (`stoppedWriteNote`, `retry`), or
 *  `undefined` where the newest press did not end stopped, so the surface shows its own text for
 *  the refusal instead. `what` is what Dispatch has not confirmed and `made` what the write does
 *  once it lands, as `stoppedWriteNote` takes them; the method the Retry's sentence reads is the
 *  write's own, so no site states it a second time (`KeyedWriteResult.method`). */
export function stoppedNote<
  W extends { readonly error: unknown; readonly method: WriteMethod | undefined },
>(write: W, what: string, made: string): string | undefined {
  return endedStopped(write)
    ? stoppedWriteNote(what, made, { method: write.method, stopped: write.error })
    : undefined;
}

/** The sentence a surface shows where Dispatch refused its own Retry of a kept write
 *  (`KeptSurfaceWrite.refused`): Dispatch's words of why (`apiErrorMessage`). */
export function refusedRetryNote(refused: Error): string {
  return apiErrorMessage(refused, NETWORK_ERROR_MESSAGE);
}

/** The sentence a surface shows for the write it took up (`KeptSurfaceWrite`), under its Retry
 *  and Discard: `stoppedWriteNote` of `what` and `made`, with the kept write's own method and
 *  refusal, as `stoppedNote` gives it for a press's own stop; or, where Dispatch refused the
 *  surface's own Retry of it (`refused`), Dispatch's words of why (`refusedRetryNote`). */
export function keptNote(
  kept: Pick<KeptSurfaceWrite, "method" | "refusal" | "refused">,
  what: string,
  made: string
): string {
  return kept.refused === undefined
    ? stoppedWriteNote(what, made, { method: kept.method, stopped: kept.refusal })
    : refusedRetryNote(kept.refused);
}

/** The sentence a surface shows for its write Dispatch refused, naming the press it refused -
 *  `what` it could not do, as `revoke your sign-in on devbox` - with Dispatch's own words of why
 *  after it where Dispatch gave any (`apiErrorMessage`). A surface whose one line speaks for many
 *  subjects says which one this way (`useRefusalOfSubject`). */
export function refusedNote(what: string, refusal: unknown): string {
  const why = apiErrorMessage(refusal, "");
  return why === "" ? `Couldn't ${what}.` : `Couldn't ${what} — ${why}`;
}

/**
 * Whether a surface shows the refusal of `write`'s newest press: while the subject that press was
 * about is still on the surface (`here`, handed the press's variables), and never after. A surface
 * drawn once for many subjects - a table of rows, a list under the reader's filters, the shell
 * under whoever is signed in - holds one refusal for all of them, and one that outlived its
 * subject would tell the reader something false about what is in front of them, its Retry a
 * press of something gone. So the moment `here` stops holding - the row removed or renamed, the
 * filter changed, another person signed in - the write lets that refusal go (`reset`), before the
 * screen is drawn, and it does not come back with the subject.
 */
export function useRefusalOfSubject<TVariables>(
  write: {
    readonly isError: boolean;
    readonly reset: () => void;
    readonly variables: TVariables | undefined;
  },
  here: (variables: TVariables) => boolean
): boolean {
  const gone = write.isError && write.variables !== undefined && !here(write.variables);
  const { reset } = write;
  useLayoutEffect(() => {
    if (gone) reset();
  }, [gone, reset]);
  return write.isError && !gone;
}

/** The callbacks a surface hands one `mutate`, as TanStack calls them with the press the hook made
 *  of it: each is handed that press's variables, as it would be from a `useMutation` of its own. */
function pressCallbacks<TData, TVariables, TContext>(
  callbacks: MutateOptions<TData, DefaultError, TVariables, TContext> | undefined
): MutateOptions<TData, DefaultError, Press<TVariables>, TContext> | undefined {
  if (callbacks === undefined) {
    return undefined;
  }
  const { onError, onSettled, onSuccess } = callbacks;
  return {
    onError:
      onError &&
      ((error, press, result, context) => onError(error, press.variables, result, context)),
    onSettled:
      onSettled &&
      ((data, error, press, result, context) =>
        onSettled(data, error, press.variables, result, context)),
    onSuccess:
      onSuccess &&
      ((data, press, result, context) => onSuccess(data, press.variables, result, context)),
  };
}

/**
 * The one way a surface that is not a composer writes to Dispatch: each `mutate` is one press,
 * made under a key of its own and tried under it until Dispatch decides it, shown by the shell's
 * pending-writes indicator while it is out and, refused, with Retry and Discard (`Writes.run`) -
 * no Retry for a conflict only the reader can settle (`isConflict`), which its kind's surface may
 * take to settle with them (`WriteKind.claims`).
 * The mutation settles with Dispatch's answer - `null` for a landing without one - its refusal, or
 * `SendStoppedError` once the reader stops it, so the surface keeps its optimistic state until
 * then and rolls it back on anything but a landing.
 *
 * A press the reader stopped is no verdict: it may have reached Dispatch, which answers the key
 * of a `POST` or a `PATCH` with what it did there; a `PUT` or a `DELETE` sends no key, and is the
 * same change however often it is made. So the hook holds every press that ended stopped,
 * under its key, and that press belongs to the press that made it: the surface's own Retry
 * makes it again, through `retry` where the Retry is of the surface's newest press, or
 * through the handle `stopped` gives and `again` where more than one press is out at once. A
 * `mutate` or `mutateAsync` is a press the person made anew and always goes under a new key,
 * whatever its variables are: the hook never matches a press by its variables, by identity or by
 * value, so a later press of equal values - a title typed again, Approve after a change request -
 * is a write Dispatch decides, never one it answers with what the stopped press did there while
 * the person's own choice is dropped in silence. Where the stopped press had landed, the later
 * press is a second write: Dispatch refuses it where that would be wrong - a name the owner holds
 * now, an upload's base the document has moved past - and the person reads that refusal, and a
 * field ends at the value the person chose last. A Retry after Dispatch's own refusal is a press
 * of its own too, since Dispatch would answer the old key with that refusal.
 *
 * The shell's pending writes show a stopped press too, from the stop on, and can make it again
 * (`Writes.retry`) or drop it (`Writes.discard`): the hook never claims it (`Writes.claim` takes
 * only a conflict), so the surface's note and the shell's row act on the one write. The row has no
 * `alert` role, as no row of Pending changes has (`PendingWritesIndicator`).
 * Once that write lands or is discarded, the hook holds the press no longer and, where it is the
 * press the hook made last (`mutate`, `mutateAsync` or `again`), clears its error (`reset`), so
 * the surface's note that Dispatch has not confirmed it goes with the row. No press of the hook
 * awaited that landing, so none of the surface's own callbacks run for it; the store reads every
 * query again instead, as it does for each landing of a plain write no press awaited
 * (`plainWrite`, `Writes.#landed`). The press the hook made last is not always the newest press
 * React drew (`variables`): a press made just before that landing is not drawn yet, and it keeps
 * its own pending state and its refusal. The surface's own Retry of the press (`retry`, `again`)
 * lets the stopped row go as it makes the press again under the same key (`Writes.supersede`), so
 * the shell's line never names the write twice.
 *
 * A Retry (`retry`, `again`) runs the newest render's `write` or `request`, and its callbacks,
 * with the press's own variables. So a press carries every value they read - an upload's base
 * and summary (`UploadPress`), the ask a card's press is of (`AskPress`) - and its Retry sends
 * what its key covers, whatever the surface shows by then.
 *
 * TanStack runs each press as the hook made it (`KeyedPress`), the key with it, so the key goes
 * with its own press however many are out at once; the surface's callbacks and the result's
 * `variables` are the press's own variables, as from a `useMutation` of its own. It runs whether
 * or not the browser says it is online (`networkMode: "always"`): the write's own tries wait out a
 * network that is down, and a mutation TanStack paused offline would make none, never go late and
 * never offer Stop trying. A press that lands with no answer is kept as `unanswered` for the
 * surface to say so, until the next press or `forgetUnanswered`.
 *
 * Each press keeps the press the reader made it under (`pressOfWrite`) live until TanStack
 * settles it (`outUntilSettled`): while the store has the write out (`pressFollowsWrite`), and
 * then through the read its surface returns from `onSuccess` or `onSettled`, or its `reread`,
 * failed or not. The press's bound (`ACTION_BOUND_MS`) counts from that settling.
 *
 * A write given `holds` holds back the reads of those queries from its press until Dispatch has
 * taken it (`KeyedWriteOptions.holds`): TanStack counts the write as pending until its
 * `onSettled` has run, which may itself read those queries again, so the hold ends as `onSuccess`
 * or `onError` returns, if its event or its deadline has not ended it first, rather than when the
 * write settles.
 */
export function useKeyedWrite<TData, TVariables = void, TContext = unknown, D = null, K = D>({
  detail,
  drawnFor,
  endsWithSession,
  file,
  holds,
  inline,
  issue,
  keyed,
  kind,
  label,
  made,
  method,
  onError,
  onKeptError,
  onKeptSuccess,
  onMutate,
  onSettled,
  onSuccess,
  refreshesUnanswered,
  request,
  reread,
  subject,
  target,
  write,
  ...options
}: KeyedWriteOptions<TData, TVariables, TContext, D, K>): KeyedWriteResult<
  TData,
  TVariables,
  TContext
> {
  const writes = useWrites();
  /** Every key pressed by this hook instance, so this instance shows its own press through its
   *  own mutation state rather than `kept` or `keptPending`. */
  const ownKeys = useRef(new Set<string>());
  /** Every press the reader stopped that is neither made again, landed by the shell's Retry nor
   *  dropped by its Discard, newest first. Each is reached by its own object alone: `again` of
   *  the handle `stopped` gave, or `retry` of the newest press. */
  const held = useRef<readonly Press<TVariables>[]>([]);
  /** The press the hook made last (`mutate`, `mutateAsync`, `again`), set as it is made, before
   *  TanStack tells React of it. */
  const newestMade = useRef<Press<TVariables> | undefined>(undefined);
  const [unanswered, setUnanswered] = useState<UnansweredLanding<TVariables> | undefined>(
    undefined
  );
  const forgetUnanswered = useCallback(() => setUnanswered(undefined), []);
  /** The method of the request a press of `variables` makes. */
  const methodOf = (variables: TVariables): WriteMethod =>
    request !== undefined
      ? request(variables).method
      : typeof method === "function"
        ? method(variables)
        : method;
  const mutation = useMutation<TData | null, DefaultError, Press<TVariables>, TContext>({
    ...options,
    mutationFn: (press) => {
      const { key, variables } = press;
      setUnanswered(undefined);
      const spec = {
        // A press names a kind and its record together, or neither (`KeyedWriteKind`): with
        // neither it is a plain write, whose record is `D`'s default, `null`.
        detail: (detail === undefined ? null : detail(variables)) as D,
        endsWithSession,
        file: file?.(variables),
        inline:
          typeof inline === "function" ? (refusal: Error) => inline(variables, refusal) : inline,
        issue,
        key,
        keyed,
        kind: (kind ?? plainWrite) as WriteKind<D, K>,
        label: label(variables),
        made: typeof made === "function" ? made(variables) : made,
        presentation: "indicator",
        press: madeUnder.get(press),
        refreshesUnanswered: refreshesUnanswered?.(variables),
        subject: subject?.(variables),
      } as const;
      // A press made again under its own key (`again`) whose stopped row the shell's line still
      // shows lets that row go right before `writes.run` puts the press in its place, in the same
      // synchronous turn, so the line names the write once; a throw in `onMutate` or while the
      // request is built leaves the row, with its Retry and Discard.
      const replaceStoppedRow = () => {
        const stopped = writes
          .picked({ pressedKey: key })
          .find((row) => isStoppedRow(row) && !row.claimed);
        if (stopped !== undefined) writes.supersede(stopped.id);
      };
      let started: Promise<TData | null>;
      if (request !== undefined) {
        const builtRequest = request(variables);
        const builtTarget = target(variables);
        replaceStoppedRow();
        started = writes.run({
          ...spec,
          request: builtRequest,
          target: builtTarget,
          write: write === undefined ? undefined : (bounds) => write(variables, bounds),
        });
      } else {
        const builtMethod = methodOf(variables);
        replaceStoppedRow();
        started = writes.run({
          ...spec,
          method: builtMethod,
          write: (bounds) => write(variables, bounds),
        });
      }
      return started.then(
        (answer) => {
          if (answer === null) setUnanswered({ at: Date.now(), variables });
          return answer;
        },
        (error: unknown) => {
          if (retriesUnderItsKey(error instanceof Error ? error : undefined)) {
            held.current = [press, ...held.current];
          }
          throw error;
        }
      );
    },
    networkMode: "always",
    onError:
      onError &&
      ((error, press, result, context) => onError(error, press.variables, result, context)),
    onMutate: onMutate && ((press, context) => onMutate(press.variables, context)),
    onSettled: async (data, error, press, result, context) => {
      try {
        // A read that fails shows as its own query's error; the press waits only for its end.
        if (reread !== undefined && error === null) {
          await reread(press.variables).catch(() => undefined);
        }
        if (
          reread !== undefined &&
          error !== null &&
          endingLeftOpen({ refusal: error }, kind?.mayHaveLanded)
        ) {
          await reread(press.variables).catch(() => undefined);
        }
        return await onSettled?.(data, error, press.variables, result, context);
      } finally {
        outUntilSettled.get(press)?.();
      }
    },
    onSuccess:
      onSuccess &&
      ((data, press, result, context) => onSuccess(data, press.variables, result, context)),
    ...(holds === undefined
      ? {}
      : {
          onMutate: (press: Press<TVariables>, context: MutationFunctionContext) => {
            pressHolds.set(context, holdBackReads(context.client, holds(press.variables)));
            return onMutate?.(press.variables, context) as TContext | Promise<TContext>;
          },
          onSuccess: (
            data: TData | null,
            press: Press<TVariables>,
            result: TContext,
            context: MutationFunctionContext
          ) => {
            try {
              return onSuccess?.(data, press.variables, result, context);
            } finally {
              endHold(context);
            }
          },
          onError: (
            error: DefaultError,
            press: Press<TVariables>,
            result: TContext | undefined,
            context: MutationFunctionContext
          ) => {
            try {
              return onError?.(error, press.variables, result, context);
            } finally {
              endHold(context, refusedByDispatch(error));
            }
          },
        }),
  });
  const { mutate: makePress, mutateAsync: makePressAsync } = mutation;
  const mutate = useCallback(
    (
      ...[variables, callbacks]: Parameters<
        UseMutateFunction<TData | null, DefaultError, TVariables, TContext>
      >
    ) => {
      const press = { key: newSendKey(), variables: variables as TVariables };
      ownKeys.current.add(press.key);
      newestMade.current = press;
      madeNow(press);
      makePress(press, pressCallbacks(callbacks));
    },
    [makePress]
  );
  const mutateAsync = useCallback(
    (
      ...[variables, callbacks]: Parameters<
        UseMutateAsyncFunction<TData | null, DefaultError, TVariables, TContext>
      >
    ) => {
      const press = { key: newSendKey(), variables: variables as TVariables };
      ownKeys.current.add(press.key);
      newestMade.current = press;
      madeNow(press);
      return makePressAsync(press, pressCallbacks(callbacks));
    },
    [makePressAsync]
  );
  const stopped = useCallback(
    (wanted: (variables: TVariables) => boolean) =>
      held.current.find((press) => wanted(press.variables)),
    []
  );
  const again = useCallback(
    (press: KeyedPress<TVariables>) => {
      const made = held.current.find((each) => each === press);
      if (made === undefined) {
        return false;
      }
      held.current = held.current.filter((each) => each !== made);
      newestMade.current = made;
      madeNow(made);
      makePress(made);
      return true;
    },
    [makePress]
  );
  const newest = mutation.variables;
  // Built only once the newest press ended stopped, when its request went out: a press whose
  // request could not be built ended with that error instead, which building it here would throw.
  const newestMethod =
    newest !== undefined && mutation.error instanceof SendStoppedError
      ? methodOf(newest.variables)
      : undefined;
  const retry = useCallback(() => {
    if (newest !== undefined && !again(newest)) mutate(newest.variables);
  }, [again, mutate, newest]);
  const owns = useCallback((key: string) => ownKeys.current.has(key), []);
  // What this surface reads of `drawnFor` beside its own presses: the late state of its newest
  // press (matched by `Write.pressedKey`), and every write of the subject it did not press.
  const lateKey = newest?.key;
  const subjectWrites = useSubjectWrites<TData>({
    drawnFor,
    onKeptError,
    onKeptSuccess,
    own: {
      lateName: lateKey ?? "",
      lateOf: (row) => (lateKey !== undefined && row.pressedKey === lateKey ? true : undefined),
      lateWrites: lateKey === undefined ? [] : [{ pressedKey: lateKey }],
      owns,
    },
  });

  // A held press the shell's Retry lands, or the shell's Discard drops (the hook's doc says what
  // follows): it is let go, and where it is the press the hook made last, its error is cleared.
  // That is read from the press as it was made (`newestMade`) and not as React last drew it, so a
  // press made just before the landing, which React has not drawn yet, keeps its own state. The
  // outcome is known by the key the write was pressed under (`Write.pressedKey`), which the write
  // its kind made in its place keeps though it went under a key of its own (`WriteKind.fallback`).
  const { reset } = mutation;
  useEffect(
    () =>
      writes.onOutcome((outcome) => {
        const key = outcome.write.pressedKey;
        if (outcome.kind === "refused" || !held.current.some((press) => press.key === key)) return;
        held.current = held.current.filter((press) => press.key !== key);
        if (key === newestMade.current?.key) reset();
      }),
    [reset, writes]
  );
  // TanStack's result is a union over `status`, each member with the press it ran, and the
  // press's own variables stand in for it member by member, which the spread does not show.
  return {
    ...mutation,
    ...subjectWrites,
    again,
    forgetUnanswered,
    method: newestMethod,
    mutate,
    mutateAsync,
    owns,
    retry,
    stopped,
    unanswered,
    variables: newest?.variables,
  } as KeyedWriteResult<TData, TVariables, TContext>;
}

/**
 * What a surface drawn for a subject (`drawnFor`) reads of that subject's writes in the store,
 * beside the presses it shows through its own state (`own`): the newest kept write of it that
 * none of them made, whether such a write is out and its request, and the late state the surface
 * shows, with its Stop trying (`SubjectWrites`). `useKeyedWrite` reads it beside its own presses;
 * a surface drawn under an Inbox reads it beside the presses of the Inbox's writes of its kind,
 * which every surface drawn for the press's ask shows as its own (`useAskWrites`).
 *
 * The surface's own Retry of the kept write (`kept.retry()`) is followed while it is out, as
 * `late`, `keptPending` and `onKeptSuccess` say, and the kept note becomes an `alert` on this
 * surface alone where that Retry ends stopped in this page. Where Dispatch refuses it, a surface
 * outside a host's hold says the refusal there as its one `alert` (`onKeptError`, or its kept
 * note, `KeptSurfaceWrite.refused`), and the refusal goes with the surface. A surface drawn under
 * a host's hold (`hold`, the Inbox's) is drawn for its subject in the hold while it is, and the
 * hold hears the refusal in its place (`KeptRetryHold`): every surface drawn for the subject reads
 * the refusal the hold holds, as its kept note, an `alert` only where the hold announces it.
 */
export function useSubjectWrites<TData>({
  drawnFor,
  hold,
  onKeptError,
  onKeptSuccess,
  own,
}: SubjectWriteOptions<TData> & {
  readonly hold?: SurfaceHold;
  readonly own: OwnPresses;
}): SubjectWrites {
  const writes = useWrites();
  const ownRef = useRef(own);
  ownRef.current = own;
  // Track the id of any kept write this surface retried via `kept.retry()`, so `late`/`stop`,
  // `keptPending` and `onKeptSuccess` follow it while it is out; the body of the request it was
  // kept as, which `onKeptSuccess` hands on, since the store lets the request go as it lands; and
  // the refusal it was kept under, which it is shown under again where Dispatch refuses that
  // Retry (`KeptSurfaceWrite.refused`).
  const [retriedKeptId, setRetriedKeptId] = useState<number | undefined>(undefined);
  const retriedKeptRef = useRef<number | undefined>(undefined);
  retriedKeptRef.current = retriedKeptId;
  const retriedKeptBodyRef = useRef<unknown>(undefined);
  const retriedKeptRefusalRef = useRef<SendStoppedError | undefined>(undefined);
  // The id of a kept write whose Retry THIS surface pressed and which ended stopped in this page:
  // that note carries `role="alert"` (`kept.alert`), and only on this surface.
  const [alertedKeptId, setAlertedKeptId] = useState<number | undefined>(undefined);
  // The kept write whose Retry THIS surface pressed and Dispatch refused in this page, where the
  // surface names no `onKeptError` and is drawn under no host's hold: only this surface goes on
  // showing it, and as an alert.
  const [refusedRetry, setRefusedRetry] = useState<RefusedRetry | undefined>(undefined);
  // The two as the outcome listener reads them, set with them, so an outcome of any other write
  // sets neither and draws the surface again for nothing.
  const alertedKeptRef = useRef(alertedKeptId);
  alertedKeptRef.current = alertedKeptId;
  const refusedRetryRef = useRef(refusedRetry);
  refusedRetryRef.current = refusedRetry;
  const [alertedDrawnFor, setAlertedDrawnFor] = useState<string | undefined>(drawnFor);
  if (drawnFor !== alertedDrawnFor) {
    setAlertedDrawnFor(drawnFor);
    if (alertedKeptId !== undefined) setAlertedKeptId(undefined);
    if (refusedRetry !== undefined) setRefusedRetry(undefined);
  }
  const drawnForRef = useRef<string | undefined>(drawnFor);
  drawnForRef.current = drawnFor;
  const onKeptSuccessRef = useRef(onKeptSuccess);
  onKeptSuccessRef.current = onKeptSuccess;
  const onKeptErrorRef = useRef(onKeptError);
  onKeptErrorRef.current = onKeptError;

  // The host's hold, which hears Dispatch's refusal of this surface's own Retry in its place
  // (`KeptRetryHold`), and this surface as the hold knows it: one object while it is drawn, which
  // reads `onKeptError` as the surface last drew it.
  const retries = hold?.retries;
  const retriesRef = useRef(retries);
  retriesRef.current = retries;
  const [surface] = useState<KeptRetrySurface>(() => ({
    inRow: hold?.inRow ?? false,
    onKeptError: () => onKeptErrorRef.current,
  }));
  useLayoutEffect(() => {
    if (retries === undefined || drawnFor === undefined) return undefined;
    return retries.draw(drawnFor, surface);
  }, [drawnFor, retries, surface]);
  const readHeld = () =>
    retries === undefined || drawnFor === undefined ? undefined : retries.refusalOf(drawnFor);
  const heldRetry = useSyncExternalStore(retries?.subscribe ?? NO_HOLD, readHeld, readHeld);
  // The refused Retry this surface shows: the hold's for the subject, under one, else this
  // surface's own.
  const shownRefused = retries === undefined ? refusedRetry : heldRetry;

  // Whether `row` is any non-own write of `drawnFor` that is out in the store: a reload's resume,
  // Retry in Pending changes, or another surface's press or Retry (or this surface's `kept.retry()`
  // when `drawnFor` is unset). Read straight from the store by `subject`.
  const keptOut = (row: Write): boolean =>
    isLive(row) &&
    !own.owns(row.pressedKey) &&
    (drawnFor === undefined ? row.id === retriedKeptId : row.subject === drawnFor);

  // What each selection below reads of the store, and is told of the changes of: the writes of
  // `drawnFor` where the surface is drawn for a subject; else the kept write it retried
  // (`keptOut`), and for its late state the presses `lateOf` answers for too.
  const retried: readonly WritePick[] = retriedKeptId === undefined ? [] : [{ id: retriedKeptId }];
  const ofSubject: readonly WritePick[] | undefined =
    drawnFor === undefined ? undefined : [{ subject: drawnFor }];

  // The id of the kept write that is out (`keptOut`), a number, so the host is drawn again only
  // when that write changes, and not with each attempt of it.
  const keptPendingId = useWriteSelection(
    `kept-pending:${retriedKeptId ?? ""}:${drawnFor ?? ""}`,
    ofSubject ?? retried,
    (rows) => rows.find(keptOut)?.id
  );
  const keptPending = keptPendingId !== undefined;
  const keptPendingRequest =
    keptPendingId === undefined ? undefined : writes.requestOf(keptPendingId);

  // Late state of the surface's own press it shows as its own (`OwnPresses.lateOf`), scoped to
  // `drawnFor` when set so switching subjects never shows an earlier subject's late row; else of
  // any non-own write of the subject that is out (`keptOut`); else of a press of the surface's
  // own presses another surface made (an Inbox's). `live` is true only for this surface's own
  // press or own `kept.retry()`, so duplicate surfaces of a resumed or sibling write do not
  // announce twice.
  const lateRow = useWriteSelection(
    `late:${own.lateName}:${retriedKeptId ?? ""}:${drawnFor ?? ""}`,
    ofSubject ?? [...(own.lateWrites ?? [{ late: true }]), ...retried],
    (rows) => {
      let quiet: Write | undefined;
      for (const row of rows) {
        if (row.status !== "late" || !own.owns(row.pressedKey)) continue;
        if (drawnFor !== undefined && row.subject !== drawnFor) continue;
        const live = own.lateOf(row);
        if (live === true) return [row.id, row.stopping, true] as const;
        if (live === false) quiet ??= row;
      }
      const other = rows.find((each) => each.status === "late" && keptOut(each));
      // Only what `late` and `stop` read: an upload's progress and each failed attempt make the
      // late row anew, and the host is drawn again only when one of these three changes.
      if (other?.status === "late") {
        return [other.id, other.stopping, other.id === retriedKeptId] as const;
      }
      return quiet?.status === "late" ? ([quiet.id, quiet.stopping, false] as const) : undefined;
    }
  );
  const lateIdRef = useRef<number | undefined>(undefined);
  lateIdRef.current = lateRow?.[0];
  const lateStopping = lateRow?.[1];
  const lateLive = lateRow?.[2];
  const late = useMemo<LateWrite | undefined>(
    () =>
      lateStopping === undefined || lateLive === undefined
        ? undefined
        : { live: lateLive, stopping: lateStopping },
    [lateLive, lateStopping]
  );
  const stop = useCallback(() => {
    if (lateIdRef.current !== undefined) writes.stop(lateIdRef.current);
  }, [writes]);

  // The newest refused write of `drawnFor` that this surface did not press and that has a kept
  // request in the store, with the `SendStoppedError` it is shown under (`keptRefusal`): one that
  // ended without Dispatch's verdict, which every surface drawn for `drawnFor` reads straight
  // from the store, or one whose own Retry Dispatch refused (`shownRefused`): under a host's hold
  // the one the hold holds for the subject, which every surface drawn for it shows, and else the
  // one whose Retry this surface pressed, which only this hook instance shows. No surface claims
  // it; a surface that pressed it says it through its own error (`stoppedNote`).
  const keptRow = useWriteSelection(
    `kept:${drawnFor ?? ""}:${shownRefused?.id ?? ""}`,
    ofSubject ?? [],
    (rows) => {
      if (drawnFor === undefined) return undefined;
      for (let i = rows.length - 1; i >= 0; i -= 1) {
        const row = rows[i];
        if (
          row !== undefined &&
          keptRefusal(row, shownRefused) !== undefined &&
          row.subject === drawnFor &&
          !own.owns(row.pressedKey) &&
          writes.requestOf(row.id) !== undefined
        ) {
          return row;
        }
      }
      return undefined;
    }
  );
  const kept = useMemo<KeptSurfaceWrite | undefined>(() => {
    if (keptRow?.status !== "refused") return undefined;
    // `held` is what the store holds the write refused with as this surface shows it, which its
    // Discard drops it under alone: the `SendStoppedError` it ended with, or Dispatch's refusal
    // of a surface's own Retry of it (`refused`).
    const { id, refusal: held } = keptRow;
    const refusal = keptRefusal(keptRow, shownRefused);
    // A kept write is shown and made again as the request it was kept as, whose method its
    // sentence reads: one the store holds no request of is no write a surface can say.
    const keptRequest = writes.requestOf(id);
    if (refusal === undefined || keptRequest === undefined) return undefined;
    const refused = isStoppedRow(keptRow) ? undefined : held;
    // A refused Retry is this surface's own alert outside a host's hold. Under one it is an
    // alert only where the hold announces it: on the surface the hold chose to say it, or on the
    // ask's row (`HeldRetryRefusal.alert`).
    const refusedAlert =
      refused !== undefined &&
      (retries === undefined ||
        heldRetry?.alert === surface ||
        (heldRetry?.alert === "row" && surface.inRow));
    return {
      alert: id === alertedKeptId || refusedAlert,
      body: keptRequest.body,
      discard: () => {
        const [row] = writes.picked({ id });
        if (row?.status !== "refused" || row.refusal !== held) return false;
        setAlertedKeptId(undefined);
        setRefusedRetry(undefined);
        return writes.discard(id);
      },
      id,
      method: keptRequest.method,
      refusal,
      refused,
      retry: () => {
        retriedKeptRef.current = id;
        retriedKeptBodyRef.current = keptRequest.body;
        retriedKeptRefusalRef.current = refusal;
        setRetriedKeptId(id);
        setAlertedKeptId(undefined);
        setRefusedRetry(undefined);
        if (retries !== undefined && drawnFor !== undefined) {
          retries.retried(id, drawnFor, refusal, surface);
        }
        writes.retry(id);
      },
    };
  }, [alertedKeptId, drawnFor, heldRetry, keptRow, retries, shownRefused, surface, writes]);

  useEffect(
    () =>
      writes.onOutcome((outcome) => {
        if (outcome.write.id === retriedKeptRef.current) {
          const body = retriedKeptBodyRef.current;
          const refusal = retriedKeptRefusalRef.current;
          retriedKeptRef.current = undefined;
          retriedKeptBodyRef.current = undefined;
          retriedKeptRefusalRef.current = undefined;
          setRetriedKeptId(undefined);
          if (drawnForRef.current !== undefined && outcome.write.subject === drawnForRef.current) {
            const onKeptRefusal = onKeptErrorRef.current;
            if (outcome.kind === "landed") {
              onKeptSuccessRef.current?.(outcome.answer as TData | null, outcome.write, body);
            } else if (outcome.kind === "refused" && outcome.refusal instanceof SendStoppedError) {
              // This surface's own Retry ended stopped in this page, so its kept note is an alert
              // on this surface alone.
              alertedKeptRef.current = outcome.write.id;
              setAlertedKeptId(outcome.write.id);
            } else if (outcome.kind === "refused" && retriesRef.current === undefined) {
              // Under a host's hold the hold hears Dispatch's refusal in this surface's place
              // (`KeptRetryHold`); outside one the surface says it.
              if (onKeptRefusal !== undefined) {
                // The surface says Dispatch's refusal itself, so the refused write goes before it
                // does: Pending changes never says it a second time beside the surface's own.
                writes.supersede(outcome.write.id);
                onKeptRefusal(outcome.refusal, outcome.write);
              } else if (refusal !== undefined) {
                // The surface says no refusal of its own, so its kept note says Dispatch's, as an
                // alert on this surface alone, while the store holds the write refused with it.
                const shown = { id: outcome.write.id, refusal, refused: outcome.refusal };
                refusedRetryRef.current = shown;
                setRefusedRetry(shown);
              }
            }
          }
          return;
        }
        if (alertedKeptRef.current === outcome.write.id) {
          alertedKeptRef.current = undefined;
          setAlertedKeptId(undefined);
        }
        if (refusedRetryRef.current?.id === outcome.write.id) {
          refusedRetryRef.current = undefined;
          setRefusedRetry(undefined);
        }
        // Any non-own write of `drawnFor` that lands in the store: a reload's resume, Pending
        // changes' Retry, or another surface's press or Retry.
        if (
          outcome.kind === "landed" &&
          drawnForRef.current !== undefined &&
          outcome.write.subject === drawnForRef.current &&
          !ownRef.current.owns(outcome.write.pressedKey)
        ) {
          onKeptSuccessRef.current?.(outcome.answer as TData | null, outcome.write);
        }
      }),
    [writes]
  );
  return { kept, keptPending, keptPendingRequest, late, stop };
}
