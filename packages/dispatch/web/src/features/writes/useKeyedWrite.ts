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
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import {
  apiErrorMessage,
  type WriteBounds,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import { type EndReadHold, holdBackReads, type ReadHold } from "../../api/query-client";
import { newSendKey } from "../../lib/send-key";
import {
  keyExpired,
  refusedByDispatch,
  retriesUnderItsKey,
  SendStoppedError,
  stoppedWriteNote,
} from "./keyed-write";
import { plainWrite, useWrites, type WriteKind } from "./write-store";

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
  /** What the storage-refused note names the write as. */
  readonly what?: string | ((variables: TVariables) => string);
  /** Whether this surface shows Dispatch's refusal itself. A function decides it per write,
   *  from its variables and the refusal. A stopped write stays in Pending changes either way. */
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
  readonly replaces?: number;
}

interface HeldPress<TVariables> {
  readonly press: Press<TVariables>;
  readonly refusal: SendStoppedError;
  readonly id: number | undefined;
  readonly keyedSent: boolean;
}

/** `useMutation`'s result, with the one "made, but Dispatch lost its answer" state every create
 *  form shows (`LandedWithoutAnswer`): the last press that landed with `null`, until the next
 *  press starts or the form lets it go (`forgetUnanswered`, on an edit); and the Retry of a press
 *  the reader stopped, which the surface makes again (`retry`, `stopped`, `again`, `replace`).
 *  A Retry or Discard in Pending changes lets the press go and clears its error if it was the
 *  last press the hook made. */
export type KeyedWriteResult<TData, TVariables, TContext> = UseMutationResult<
  TData | null,
  DefaultError,
  TVariables,
  TContext
> & {
  readonly unanswered: UnansweredLanding<TVariables> | undefined;
  readonly forgetUnanswered: () => void;
  /** The surface's Retry of its newest press, the press its refusal is about. Where the reader
   *  stopped that press, Retry uses its key while Dispatch holds it (`again`). Dispatch
   *  answers a `POST` or a `PATCH` under that key with what it did there, and a `PUT` or a
   *  `DELETE`, which sends no key, is the same change made again. Where Dispatch refused it, the
   *  Retry is a new press of the same variables under a new key, since Dispatch would answer the
   *  old key with that refusal. Nothing where the hook has made no press. */
  readonly retry: () => void;
  /** The press the reader stopped that `wanted` picks out by its variables, or `undefined` where
   *  the hook holds no stopped press that is that one. The hook holds every press that ended
   *  stopped and still has to retry, newest first. More than one press of a hook can be out at
   *  once - a paste of several files is several presses - and the refusal a surface shows
   *  follows its newest press, which is not always the press the reader stopped last. So such
   *  a surface's Retry names the press its refusal is about and makes it again (`again`). */
  readonly stopped: (
    wanted: (variables: TVariables) => boolean
  ) => KeyedPress<TVariables> | undefined;
  /** Makes `press` again under its key while Dispatch holds it, or under a new key once it
   *  is spent. With `reportExpiry`, the first Retry under a spent key sends nothing and reports
   *  that the key expired; a Retry after that refusal uses a new key. Returns false if the hook
   *  no longer holds that stopped press. */
  readonly again: (
    press: KeyedPress<TVariables>,
    options?: { readonly reportExpiry: true }
  ) => boolean;
  /** Replaces a stopped press with new variables under a new key. Returns false if the hook
   *  no longer holds that stopped press. */
  readonly replace: (press: KeyedPress<TVariables>, variables: TVariables) => boolean;
  /** The method of the newest press's request where the reader stopped that press, the press
   *  `retry` makes again, so a surface's sentence of that Retry reads it here rather than stating
   *  it a second time (`endedStopped`, `stoppedWriteNote`); `undefined` while the newest press did
   *  not end stopped. */
  readonly method: WriteMethod | undefined;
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
 * A Retry or Discard in Pending changes (`Writes.retry`, `Writes.discard`) ends the surface's
 * stopped note at once, without waiting for the Retry's answer. The hook lets the press go when
 * its refused row leaves or changes state, and clears its error only if it was the last press
 * the hook actually made, even if React has not drawn that press yet. No press of the hook
 * awaits that Retry, so none of the surface's own callbacks run for it; the store reads every
 * query again for a plain write that lands with no press awaiting it (`Writes.#landed`).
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
  endsWithSession,
  file,
  holds,
  inline,
  issue,
  keyed,
  kind,
  label,
  method,
  onError,
  onMutate,
  onSettled,
  onSuccess,
  request,
  target,
  what,
  write,
  ...options
}: KeyedWriteOptions<TData, TVariables, TContext, D, K>): KeyedWriteResult<
  TData,
  TVariables,
  TContext
> {
  const writes = useWrites();
  // Each stopped press is reached by its own object, never by its variables.
  const held = useRef<HeldPress<TVariables>[]>([]);
  /** The press the hook made last, set as it is made, before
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
        presentation: "indicator",
        replaces: press.replaces,
        what: typeof what === "function" ? what(variables) : what,
      } as const;
      return (
        write === undefined
          ? writes.run({ ...spec, request: request(variables), target: target(variables) })
          : writes.run({
              ...spec,
              method: methodOf(variables),
              write: (bounds) => write(variables, bounds),
            })
      ).then(
        (answer) => {
          if (answer === null) setUnanswered({ at: Date.now(), variables });
          return answer;
        },
        (error: unknown) => {
          if (error instanceof SendStoppedError) {
            const row = writes
              .rows()
              .find(
                (row) => row.pressedKey === key && row.status === "refused" && row.refusal === error
              );
            held.current.unshift({
              id: row?.id,
              keyedSent: row?.keyed === true && row.sent,
              press,
              refusal: error,
            });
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
      newestMade.current = press;
      return makePressAsync(press, pressCallbacks(callbacks));
    },
    [makePressAsync]
  );
  const stopped = useCallback(
    (wanted: (variables: TVariables) => boolean) =>
      held.current.find(({ press }) => wanted(press.variables))?.press,
    []
  );
  const makeAgain = useCallback(
    (
      press: KeyedPress<TVariables>,
      variables: TVariables,
      keyMode: "replace" | "report-expiry" | "automatic"
    ) => {
      const index = held.current.findIndex((each) => each.press === press);
      const stopped = held.current[index];
      if (stopped === undefined) return false;
      const { id, keyedSent, press: previous, refusal } = stopped;
      const newKey =
        keyMode === "replace" ||
        !retriesUnderItsKey(refusal) ||
        (keyMode === "automatic" && keyedSent && keyExpired(previous.key, Date.now()));
      const made = { key: newKey ? newSendKey() : previous.key, replaces: id, variables };
      held.current.splice(index, 1);
      newestMade.current = made;
      makePress(made);
      return true;
    },
    [makePress]
  );
  const again = useCallback<KeyedWriteResult<TData, TVariables, TContext>["again"]>(
    (press, options) =>
      makeAgain(press, press.variables, options?.reportExpiry ? "report-expiry" : "automatic"),
    [makeAgain]
  );
  const replace = useCallback(
    (press: KeyedPress<TVariables>, variables: TVariables) => makeAgain(press, variables, "replace"),
    [makeAgain]
  );
  const newest = mutation.variables;
  // Built only once the newest press ended stopped, when its request went out: a press whose
  // request could not be built ended with that error instead, which building it here would throw.
  const newestMethod =
    newest !== undefined && mutation.error instanceof SendStoppedError
      ? methodOf(newest.variables)
      : undefined;
  const retry = useCallback(() => {
    if (newest === undefined) return;
    if (mutation.error instanceof SendStoppedError) again(newest);
    else mutate(newest.variables);
  }, [again, mutate, mutation.error, newest]);
  const { reset } = mutation;
  useEffect(
    () =>
      writes.subscribe(() => {
        const presses = held.current;
        if (presses.length === 0) return;
        const rows = writes.rows();
        let resetNewest = false;
        for (let index = presses.length - 1; index >= 0; index--) {
          const stopped = presses[index];
          if (
            stopped?.id === undefined ||
            rows.some(
              (row) =>
                row.id === stopped.id && row.status === "refused" && row.refusal === stopped.refusal
            )
          ) {
            continue;
          }
          presses.splice(index, 1);
          if (stopped.press === newestMade.current) resetNewest = true;
        }
        if (resetNewest) reset();
      }),
    [reset, writes]
  );
  // TanStack's result is a union over `status`, each member with the press it ran, and the
  // press's own variables stand in for it member by member, which the spread does not show.
  return {
    ...mutation,
    again,
    forgetUnanswered,
    method: newestMethod,
    mutate,
    mutateAsync,
    replace,
    retry,
    stopped,
    unanswered,
    variables: newest?.variables,
  } as KeyedWriteResult<TData, TVariables, TContext>;
}
