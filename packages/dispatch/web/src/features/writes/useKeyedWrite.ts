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
  useReducer,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import {
  apiErrorMessage,
  type WriteBounds,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import { type EndReadHold, holdBackReads, type ReadHold } from "../../api/query-client";
import { newSendKey } from "../../lib/send-key";
import { type KeptSurface, keptSurfacesOf } from "./kept-surfaces";
import {
  refusedByDispatch,
  retriesUnderItsKey,
  SendStoppedError,
  stoppedWriteNote,
} from "./keyed-write";
import { useSurfaceShown } from "./ShownSurfaces";
import {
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
  "mutationFn" | "networkMode"
> & {
  /** What the shell's pending-writes indicator names this write, in the reader's words. */
  readonly label: (variables: TVariables) => string;
  /** What the write does once it lands, in the reader's words (`WriteSpec.made`): what the
   *  shell's rows say it may have been once it ends without Dispatch's verdict. Left out,
   *  `saved`. */
  readonly made?: string;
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
  /** `false` for a write that goes under no key whatever its method (`WriteSpec.keyed`). */
  readonly keyed?: false;
  /** Names the surface subject each press belongs to (`WriteSpec.subject`), such as
   *  `answer:<ask id>`, kept with the write across a reload so a surface drawn for that subject
   *  takes it up again (`drawnFor`, `kept`). */
  readonly subject?: (variables: TVariables) => string;
  /** The subject this surface is drawn for now: while set, the hook gives as `kept` the newest
   *  kept write of that subject that no press of an instance drawn for it made and that ended
   *  without Dispatch's verdict (`SendStoppedError`). A page may draw more than one surface for
   *  one subject - the issue page draws an open ask as its turn in the Conversation and as its
   *  card in the review margin - and the write is one alert all the same: the first of them that
   *  is still drawn for it shows it, and the next one once that one goes (`KeptSurfaces`). It
   *  never claims that write (`Writes.claim`): Pending changes shows it too, with no `alert`
   *  role, since the surface's note is the one alert, and both act on the one write. A surface
   *  drawn inside `ShownSurfaces shown={false}` - a tab the page keeps mounted while it hides it -
   *  is drawn for no subject, whatever this says: it joins none, shows no kept write, holds no
   *  `keptPending` but for the kept write it made again itself, and is told of no kept write's
   *  outcome (`onKeptSuccess`, `onKeptError`), so the surface the reader can see shows it. */
  readonly drawnFor?: string;
  /** Called when a kept write of `drawnFor` that this hook instance did not press lands while
   *  this surface is still drawn for that subject - after `kept.retry()`, or one a reload took up
   *  (`Write.resumed`) and made again on its own - so the surface can show the outcome its own
   *  landing shows. Another surface's own press of the same subject is none of this one's.
   *  `body` is the body of the request `kept.retry()` made again (`KeptSurfaceWrite.body`), which
   *  a surface reads the reader's own words back from where Dispatch's answer gives none;
   *  `undefined` for one a reload made again on its own. */
  readonly onKeptSuccess?: (data: TData | null, write: Write, body?: unknown) => void;
  /** Called when a kept write of `drawnFor` that this hook retried via `kept.retry()` is refused
   *  by Dispatch while still drawn for that subject (not a `SendStoppedError`, which shows as
   *  `kept` again instead). The surface says that refusal itself, so the store lets the refused
   *  write go first (`Writes.supersede`) and Pending changes never says it a second time; a
   *  surface that leaves Dispatch's refusals to Pending changes names no `onKeptError`, and the
   *  row stays there. */
  readonly onKeptError?: (error: Error, write: Write) => void;
} & KeyedWriteMade<TData, TVariables> &
  KeyedWriteKind<TVariables, D, K>;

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
 *  from its request alone. Writes to one target - one issue's fields - go out in press order, so
 *  an older one never lands after a newer one; each names the request its client method's
 *  builder makes (`issuePatchRequest`), which is what goes out (`api.send`) and what a write
 *  waiting its turn is kept as for a reload, so the two can never differ, and nothing of it runs
 *  until its turn comes (`WriteSpec.request`). */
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
      readonly write?: undefined;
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
 *  retried one, or one a reload took up), once it is past `SEND_DEADLINE_MS` and still being
 *  tried: `stopping` is true once the reader pressed Stop trying and while its in-flight attempt
 *  is still out. */
export interface LateWrite {
  readonly stopping: boolean;
}

/** A refused write of `drawnFor` that no press of an instance drawn for that subject made and
 *  that ended without Dispatch's verdict (`SendStoppedError`: stopped, interrupted, key spent),
 *  which one surface drawn for that subject shows with Retry and Discard, the first that is still
 *  drawn for it (`KeptSurfaces`). The surface never claims it: Pending changes shows the same
 *  write, with no `alert` role, and the note and the row act on it alike, so both go once it
 *  lands or is discarded. */
export interface KeptSurfaceWrite {
  readonly id: number;
  readonly refusal: SendStoppedError;
  readonly method: WriteMethod;
  /** The body of the request it was kept as (`Writes.requestOf`), which a surface reads the
   *  reader's own words back from; `undefined` where it names none. */
  readonly body: unknown;
  /** Makes this kept write again through `Writes.retry(id)` (under its own key while
   *  `retriesUnderItsKey` holds). */
  readonly retry: () => void;
  /** Drops this kept write through `Writes.discard(id)`. */
  readonly discard: () => void;
}

/** A store row that ended without Dispatch's verdict (`SendStoppedError`: stopped, interrupted,
 *  key spent), as a surface shows one. */
type StoppedRow = Write & { readonly status: "refused"; readonly refusal: SendStoppedError };

function isStoppedRow(row: Write): row is StoppedRow {
  return row.status === "refused" && row.refusal instanceof SendStoppedError;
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
  /** Set while the newest press of `drawnFor` (when set) is past `SEND_DEADLINE_MS` and still
   *  being tried, or, where none is, a kept write of it that is out (`keptPending`): the one this
   *  surface made again (`kept.retry()`), or any, on the one surface that shows the subject's
   *  kept write (`KeptSurfaces`), so a write a reload resumed says it is still sending, with Stop
   *  trying, where the reader would read it once it stops; `undefined` otherwise. */
  readonly late: LateWrite | undefined;
  /** Stops trying the late write (`Writes.stop(id)`). No-op when `late` is `undefined`. */
  readonly stop: () => void;
  /** The newest refused write of `drawnFor` that no press of an instance drawn for that subject
   *  made and that ended without Dispatch's verdict (`SendStoppedError`), shown by this surface
   *  while it is the first still drawn for that subject (`KeptSurfaces`), and by Pending changes
   *  too; `undefined` when there is none, on every other surface drawn for the subject, and for
   *  one the store holds no request of, whose method no surface could say. */
  readonly kept: KeptSurfaceWrite | undefined;
  /** Whether a kept write of `drawnFor` is out - waiting its turn, sending or late - that no
   *  press of this instance made: one a reload took up (`Write.resumed`) and made again on its
   *  own, or made again by a Retry - this surface's (`kept.retry()`), another surface's or
   *  Pending changes' own. Every surface drawn for the subject is then pending in all but name:
   *  one whose press would send the same words a second time under a new key holds its controls
   *  as it holds them for `isPending`, while one whose every press names a change of its own -
   *  the Inbox's Dismiss - reads none of it, and its press waits behind the kept write in their
   *  target's line. Another instance's own press that no reload took up is none of this one's:
   *  the drawer's Inbox shares the subject of its dismissals with the page's, and a dismissal in
   *  one is no kept write of the other. */
  readonly keptPending: boolean;
  /** The request of the kept write `keptPending` is of, as the store holds it
   *  (`Writes.requestOf`), which a surface reads which way that write goes from - a `DELETE`, or
   *  the moment a `PUT` saves; `undefined` while `keptPending` is `false`, and for a write the
   *  store holds no request of. */
  readonly keptPendingRequest: WriteRequest | undefined;
};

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

/** The sentence a surface shows for the write it took up (`KeptSurfaceWrite`), under its Retry
 *  and Discard: `stoppedWriteNote` of `what` and `made`, with the kept write's own method and
 *  refusal, as `stoppedNote` gives it for a press's own stop. */
export function keptNote(
  kept: Pick<KeptSurfaceWrite, "method" | "refusal">,
  what: string,
  made: string
): string {
  return stoppedWriteNote(what, made, { method: kept.method, stopped: kept.refusal });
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

/** The variables of `write`'s newest press while that press is out or refused: the press the
 *  surface still shows, with its `…ing` or its refusal and Retry; `undefined` once Dispatch has
 *  decided it, or before any press. A host may draw one control for one subject after another,
 *  so what a live write asks the list around it to hold is this press's subject, never the one
 *  the control is drawn for by then (`useLiveRegistration`). */
export function livePress<TVariables>(write: {
  readonly isError: boolean;
  readonly isPending: boolean;
  readonly variables: TVariables | undefined;
}): TVariables | undefined {
  return write.isPending || write.isError ? write.variables : undefined;
}

/** Registers `subject` with `register` while a write of it is live: `true` once it is, and
 *  `false` once the write is decided, the subject changes, or the surface goes. `subject` is the
 *  live press's own (`livePress`), and `undefined` registers nothing. */
export function useLiveRegistration(
  subject: string | undefined,
  register: (subject: string, live: boolean) => void
): void {
  useEffect(() => {
    if (subject === undefined) return;
    register(subject, true);
    return () => register(subject, false);
  }, [register, subject]);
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
 * only a conflict), so the surface's note and the shell's row act on the one write, and the row
 * has no `alert` role, since the surface's note is the one alert (`PendingWritesIndicator`).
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
 * A write given `holds` holds back the reads of those queries from its press until Dispatch has
 * taken it (`KeyedWriteOptions.holds`): TanStack counts the write as pending until its
 * `onSettled` has run, which may itself read those queries again, so the hold ends as `onSuccess`
 * or `onError` returns, if its event or its deadline has not ended it first, rather than when the
 * write settles.
 */
export function useKeyedWrite<TData, TVariables = void, TContext = unknown, D = null, K = D>({
  detail,
  drawnFor: drawnForOption,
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
  request,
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
  // A surface inside a part the page hides (`ShownSurfaces`) is drawn for no subject: every use
  // of `drawnFor` below reads this, as the option's doc says.
  const shown = useSurfaceShown();
  const drawnFor = shown ? drawnForOption : undefined;
  /** Every key pressed by this hook instance, so no instance drawn for its subject takes up one
   *  of its own presses as `kept`. */
  const ownKeys = useRef(new Set<string>());
  /** This instance as the instances drawn for its subject know it (`KeptSurfaces`). */
  const [surface] = useState<KeptSurface>(() => ({ ownKeys: ownKeys.current }));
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
    write === undefined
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
        made,
        presentation: "indicator",
        subject: subject?.(variables),
      } as const;
      // A press made again under its own key (`again`) whose stopped row the shell's line still
      // shows lets that row go right before `writes.run` puts the press in its place, in the same
      // synchronous turn, so the line names the write once; a throw in `onMutate` or while the
      // request is built leaves the row, with its Retry and Discard.
      const replaceStoppedRow = () => {
        const stopped = writes
          .rows()
          .find((row) => isStoppedRow(row) && !row.claimed && row.pressedKey === key);
        if (stopped !== undefined) writes.supersede(stopped.id);
      };
      let started: Promise<TData | null>;
      if (write === undefined) {
        const builtRequest = request(variables);
        const builtTarget = target(variables);
        replaceStoppedRow();
        started = writes.run({ ...spec, request: builtRequest, target: builtTarget });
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
    onSettled:
      onSettled &&
      ((data, error, press, result, context) =>
        onSettled(data, error, press.variables, result, context)),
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
  // Track the id of any kept write this surface retried via `kept.retry()`, so `late`/`stop`,
  // `keptPending` and `onKeptSuccess` follow it while it is out, and the body of the request it
  // was kept as, which `onKeptSuccess` hands on: the store lets the request go as it lands.
  const [retriedKeptId, setRetriedKeptId] = useState<number | undefined>(undefined);
  const retriedKeptRef = useRef<number | undefined>(undefined);
  retriedKeptRef.current = retriedKeptId;
  const retriedKeptBodyRef = useRef<unknown>(undefined);
  const drawnForRef = useRef<string | undefined>(drawnFor);
  drawnForRef.current = drawnFor;
  const onKeptSuccessRef = useRef(onKeptSuccess);
  onKeptSuccessRef.current = onKeptSuccess;
  const onKeptErrorRef = useRef(onKeptError);
  onKeptErrorRef.current = onKeptError;

  // The instances drawn for `drawnFor`, which this one joins before the paint, behind every one
  // drawn for it already, and leaves as it goes or is drawn for another subject; the number that
  // names them makes the selections of `late` and `kept` again each time one joins or leaves. Its
  // first drawing counted this instance as joined to none, and its subscription
  // (`useSyncExternalStore`) starts only after the paint, so where joining changes whether it
  // shows the subject's kept write - another instance joined it first in the same commit - it is
  // drawn again at once.
  const surfaces = keptSurfacesOf(writes);
  const surfacesVersion = useSyncExternalStore(surfaces.subscribe, () =>
    drawnFor === undefined ? 0 : surfaces.version(drawnFor)
  );
  const showsRef = useRef(false);
  showsRef.current = drawnFor !== undefined && surfaces.shows(drawnFor, surface);
  const [, drawAgain] = useReducer((count: number) => count + 1, 0);
  useLayoutEffect(() => {
    if (drawnFor === undefined) return;
    const leave = surfaces.join(drawnFor, surface);
    if (surfaces.shows(drawnFor, surface) !== showsRef.current) drawAgain();
    return leave;
  }, [drawnFor, surface, surfaces]);

  // Whether `row` is a kept write of `drawnFor` that is out and that no press of this instance
  // made: one a reload took up, made again by whichever surface's Retry or by Pending changes', or
  // the one this surface made again (`kept.retry()`), until Dispatch decides it or the reader
  // stops it again. A surface drawn for no subject follows only the one it made again. What
  // `keptPending`, `keptPendingRequest` and `late` follow of a write this instance did not press.
  const keptOut = (row: Write): boolean =>
    isLive(row) &&
    !ownKeys.current.has(row.pressedKey) &&
    (drawnFor === undefined
      ? row.id === retriedKeptId
      : row.subject === drawnFor && (row.resumed || row.id === retriedKeptId));

  // The id of the kept write that is out (`keptOut`), a number, so the host is drawn again only
  // when that write changes, and not with each attempt of it.
  const keptPendingId = useWriteSelection(
    `kept-pending:${retriedKeptId ?? ""}:${drawnFor ?? ""}`,
    (rows) => rows.find(keptOut)?.id
  );
  const keptPending = keptPendingId !== undefined;
  const keptPendingRequest =
    keptPendingId === undefined ? undefined : writes.requestOf(keptPendingId);

  // Late state of the newest press (matched by `Write.pressedKey`), scoped to `drawnFor` when set
  // so switching subjects never shows an earlier subject's late row; else of a kept write of the
  // subject that is out (`keptOut`): the one this surface made again, or, on the one instance
  // that shows the subject's kept write, any - a write a reload resumed is said there, still
  // sending with Stop trying, and comes back there as `kept` once the reader stops it.
  const lateKey = newest?.key;
  const lateRow = useWriteSelection(
    `late:${lateKey ?? ""}:${retriedKeptId ?? ""}:${drawnFor ?? ""}:${surfacesVersion}`,
    (rows) => {
      const own =
        lateKey === undefined
          ? undefined
          : rows.find(
              (row) =>
                row.pressedKey === lateKey &&
                row.status === "late" &&
                (drawnFor === undefined || row.subject === drawnFor)
            );
      const row =
        own ??
        rows.find(
          (each) =>
            each.status === "late" &&
            keptOut(each) &&
            (each.id === retriedKeptId ||
              (drawnFor !== undefined && surfaces.shows(drawnFor, surface)))
        );
      // Only what `late` and `stop` read: an upload's progress and each failed attempt make the
      // late row anew, and the host is drawn again only when one of these two changes.
      return row?.status === "late" ? ([row.id, row.stopping] as const) : undefined;
    }
  );
  const lateIdRef = useRef<number | undefined>(undefined);
  lateIdRef.current = lateRow?.[0];
  const lateStopping = lateRow?.[1];
  const late = useMemo<LateWrite | undefined>(
    () => (lateStopping === undefined ? undefined : { stopping: lateStopping }),
    [lateStopping]
  );
  const stop = useCallback(() => {
    if (lateIdRef.current !== undefined) writes.stop(lateIdRef.current);
  }, [writes]);

  // The newest refused write of `drawnFor` that no instance drawn for it pressed and that ended
  // without Dispatch's verdict (`SendStoppedError`), read straight from the store and never
  // claimed: Pending changes shows it too, and once it lands or is discarded it leaves both. The
  // first instance still drawn for the subject shows it, and every other one shows none, so a
  // page that draws the subject twice says it once; an instance that pressed it says it through
  // its own error (`stoppedNote`).
  const keptRow = useWriteSelection(`kept:${drawnFor ?? ""}:${surfacesVersion}`, (rows) => {
    if (drawnFor === undefined || !surfaces.shows(drawnFor, surface)) return undefined;
    for (let i = rows.length - 1; i >= 0; i -= 1) {
      const row = rows[i];
      if (
        row !== undefined &&
        isStoppedRow(row) &&
        row.subject === drawnFor &&
        !ownKeys.current.has(row.pressedKey) &&
        !surfaces.pressed(drawnFor, row.pressedKey)
      ) {
        return row;
      }
    }
    return undefined;
  });
  const kept = useMemo<KeptSurfaceWrite | undefined>(() => {
    if (keptRow === undefined) return undefined;
    const { id, refusal } = keptRow;
    // A kept write is shown and made again as the request it was kept as, whose method its
    // sentence reads: one the store holds no request of is no write a surface can say.
    const keptRequest = writes.requestOf(id);
    if (keptRequest === undefined) return undefined;
    return {
      body: keptRequest.body,
      discard: () => {
        writes.discard(id);
      },
      id,
      method: keptRequest.method,
      refusal,
      retry: () => {
        retriedKeptRef.current = id;
        retriedKeptBodyRef.current = keptRequest.body;
        setRetriedKeptId(id);
        writes.retry(id);
      },
    };
  }, [keptRow, writes]);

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
        if (outcome.write.id === retriedKeptRef.current) {
          const body = retriedKeptBodyRef.current;
          retriedKeptRef.current = undefined;
          retriedKeptBodyRef.current = undefined;
          setRetriedKeptId(undefined);
          if (drawnForRef.current !== undefined && outcome.write.subject === drawnForRef.current) {
            const onKeptRefusal = onKeptErrorRef.current;
            if (outcome.kind === "landed") {
              onKeptSuccessRef.current?.(outcome.answer as TData | null, outcome.write, body);
            } else if (
              outcome.kind === "refused" &&
              !(outcome.refusal instanceof SendStoppedError) &&
              onKeptRefusal !== undefined
            ) {
              // The surface says Dispatch's refusal itself, so the refused write goes before it
              // does: Pending changes, which shows every refusal it holds as an alert, never says
              // it a second time beside the surface's own.
              writes.supersede(outcome.write.id);
              onKeptRefusal(outcome.refusal, outcome.write);
            }
          }
          return;
        }
        // A kept write a reload took up that lands on its own, or by the shell's Retry: never a
        // press of this instance, nor another surface's own press of the same subject.
        if (
          outcome.kind === "landed" &&
          outcome.write.resumed &&
          drawnForRef.current !== undefined &&
          outcome.write.subject === drawnForRef.current &&
          !ownKeys.current.has(outcome.write.pressedKey)
        ) {
          onKeptSuccessRef.current?.(outcome.answer as TData | null, outcome.write);
        }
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
    again,
    forgetUnanswered,
    kept,
    keptPending,
    keptPendingRequest,
    late,
    method: newestMethod,
    mutate,
    mutateAsync,
    retry,
    stop,
    stopped,
    unanswered,
    variables: newest?.variables,
  } as KeyedWriteResult<TData, TVariables, TContext>;
}
