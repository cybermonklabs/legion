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

export type KeyedWriteOptions<TData, TVariables, TContext, D = null, K = D> = Omit<
  UseMutationOptions<TData | null, DefaultError, TVariables, TContext>,
  "mutationFn" | "networkMode" | "onSuccess"
> & {
  readonly label: (variables: TVariables) => string;
  readonly made?: string | ((variables: TVariables) => string | undefined);
  readonly inline?: boolean | ((variables: TVariables, refusal: Error) => boolean);
  readonly file?: (variables: TVariables) => File | undefined;
  readonly endsWithSession?: boolean;
  readonly issue?: string;
  readonly holds?: (variables: TVariables) => ReadHold;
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
   *  press stays the reader's through it (`madeUnder`). */
  readonly reread?: (variables: TVariables) => Promise<unknown>;
  readonly keyed?: false;
  readonly subject?: (variables: TVariables) => string | undefined;
} & SubjectWriteOptions<TData> &
  KeyedWriteMade<TData, TVariables> &
  KeyedWriteKind<TVariables, D, K>;

export interface SubjectWriteOptions<TData> {
  readonly drawnFor?: string;
  readonly onKeptSuccess?: (data: TData | null, write: Write, body?: unknown) => void;
  // biome-ignore lint/suspicious/noConfusingVoidType: a surface that keeps no refusal in a store of its own hands a callback that answers nothing, which stays valid and reads as no `true`
  readonly onKeptError?: (error: Error, write: Write) => boolean | void;
}

export interface KeptRetrySurface {
  readonly inRow: boolean;
  readonly onKeptError: () => SubjectWriteOptions<unknown>["onKeptError"];
}

export interface HeldRetryRefusal extends RefusedRetry {
  readonly alert: KeptRetrySurface | "row" | undefined;
}

export interface KeptRetryHold {
  readonly draw: (subject: string, surface: KeptRetrySurface) => () => void;
  readonly retried: (
    id: number,
    subject: string,
    refusal: SendStoppedError,
    surface: KeptRetrySurface
  ) => void;
  readonly refusalOf: (subject: string) => HeldRetryRefusal | undefined;
  readonly subscribe: (listener: () => void) => () => void;
}

export interface SurfaceHold {
  readonly inRow: boolean;
  readonly retries: KeptRetryHold;
}

const NO_HOLD = (): (() => void) => () => undefined;

export type KeyedWriteKind<TVariables, D, K> =
  | { readonly kind?: undefined; readonly detail?: undefined }
  | { readonly kind: WriteKind<D, K>; readonly detail: (variables: TVariables) => D };

export type KeyedWriteMade<TData, TVariables> =
  | {
      readonly write: (variables: TVariables, bounds: WriteBounds) => Promise<TData>;
      readonly method: WriteMethod | ((variables: TVariables) => WriteMethod);
      readonly target?: undefined;
      readonly request?: undefined;
    }
  | {
      readonly write?: (variables: TVariables, bounds: WriteBounds) => Promise<TData>;
      readonly method?: undefined;
      readonly target: (variables: TVariables) => string | undefined;
      readonly request: (variables: TVariables) => WriteRequest<TData>;
    };

export interface UnansweredLanding<TVariables> {
  readonly variables: TVariables;
  readonly at: number;
}

export interface LateWrite {
  readonly live: boolean;
  readonly stopping: boolean;
}

export interface KeptSurfaceWrite {
  readonly alert: boolean;
  readonly id: number;
  readonly refusal: SendStoppedError;
  readonly refused?: Error;
  readonly method: WriteMethod;
  readonly body: unknown;
  readonly retry: () => void;
  readonly discard: () => boolean;
}

type StoppedRow = Write & { readonly status: "refused"; readonly refusal: SendStoppedError };

function isStoppedRow(row: Write): row is StoppedRow {
  return row.status === "refused" && row.refusal instanceof SendStoppedError;
}

export interface RefusedRetry {
  readonly id: number;
  readonly refusal: SendStoppedError;
  readonly refused: Error;
}

function keptRefusal(row: Write, refused: RefusedRetry | undefined): SendStoppedError | undefined {
  if (row.status !== "refused") return undefined;
  if (row.refusal instanceof SendStoppedError) return row.refusal;
  if (refused === undefined || row.id !== refused.id) return undefined;
  return row.refusal === refused.refused ? refused.refusal : undefined;
}

const pressHolds = new WeakMap<MutationFunctionContext, EndReadHold>();

function endHold(context: MutationFunctionContext, refused = false): void {
  pressHolds.get(context)?.(refused ? 1 : 0);
  pressHolds.delete(context);
}

/** The press each press of a keyed write was made under (`pressOfWrite`), read as the reader made
 *  it, for the write the store makes of it (`WriteSpec.press`), and what keeps that press live
 *  until TanStack settles it (`pressWriteOut`). TanStack waits for the read a surface's
 *  `onSuccess` or `onSettled` returns before it settles the press, so the write stays out, and its
 *  press the reader's, through that read too, past the write's end in the store
 *  (`pressFollowsWrite`); the press's bound counts from that settling. */
const madeUnder = new WeakMap<object, { readonly press: WritePress; readonly out: () => void }>();

/** Notes the press armed now as the one `made` is made under, kept live until TanStack settles
 *  `made` (`madeUnder`). */
function madeNow(made: object): void {
  const press = pressOfWrite();
  madeUnder.set(made, { out: pressWriteOut(press), press });
}

export interface KeyedPress<TVariables> {
  readonly variables: TVariables;
}

interface Press<TVariables> extends KeyedPress<TVariables> {
  readonly key: string;
}

export type KeyedWriteResult<TData, TVariables, TContext> = UseMutationResult<
  TData | null,
  DefaultError,
  TVariables,
  TContext
> & {
  readonly unanswered: UnansweredLanding<TVariables> | undefined;
  readonly forgetUnanswered: () => void;
  readonly retry: () => void;
  readonly stopped: (
    wanted: (variables: TVariables) => boolean
  ) => KeyedPress<TVariables> | undefined;
  readonly again: (press: KeyedPress<TVariables>) => boolean;
  readonly method: WriteMethod | undefined;
  readonly owns: (key: string) => boolean;
} & SubjectWrites;

export interface SubjectWrites {
  readonly late: LateWrite | undefined;
  readonly stop: () => void;
  readonly kept: KeptSurfaceWrite | undefined;
  readonly keptPending: boolean;
  readonly keptPendingRequest: WriteRequest | undefined;
}

export interface OwnPresses {
  readonly owns: (key: string) => boolean;
  readonly lateOf: (row: Write) => boolean | undefined;
  readonly lateName: string;
  readonly lateWrites?: readonly WritePick[];
}

export function endedStopped<
  W extends { readonly error: unknown; readonly method: WriteMethod | undefined },
>(write: W): write is W & { readonly error: SendStoppedError; readonly method: WriteMethod } {
  return write.error instanceof SendStoppedError && write.method !== undefined;
}

export function stoppedNote<
  W extends { readonly error: unknown; readonly method: WriteMethod | undefined },
>(write: W, what: string, made: string): string | undefined {
  return endedStopped(write)
    ? stoppedWriteNote(what, made, { method: write.method, stopped: write.error })
    : undefined;
}

export function refusedRetryNote(refused: Error): string {
  return apiErrorMessage(refused, NETWORK_ERROR_MESSAGE);
}

export function keptNote(
  kept: Pick<KeptSurfaceWrite, "method" | "refusal" | "refused">,
  what: string,
  made: string
): string {
  return kept.refused === undefined
    ? stoppedWriteNote(what, made, { method: kept.method, stopped: kept.refusal })
    : refusedRetryNote(kept.refused);
}

export function refusedNote(what: string, refusal: unknown): string {
  const why = apiErrorMessage(refusal, "");
  return why === "" ? `Couldn't ${what}.` : `Couldn't ${what} — ${why}`;
}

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
 * settles it (`madeUnder`): while the store has the write out (`pressFollowsWrite`), and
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
  const ownKeys = useRef(new Set<string>());
  const held = useRef<readonly Press<TVariables>[]>([]);
  const newestMade = useRef<Press<TVariables> | undefined>(undefined);
  const [unanswered, setUnanswered] = useState<UnansweredLanding<TVariables> | undefined>(
    undefined
  );
  const forgetUnanswered = useCallback(() => setUnanswered(undefined), []);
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
        press: madeUnder.get(press)?.press,
        refreshesUnanswered: refreshesUnanswered?.(variables),
        subject: subject?.(variables),
      } as const;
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
        if (
          reread !== undefined &&
          (error === null || endingLeftOpen({ refusal: error }, kind?.mayHaveLanded))
        ) {
          await reread(press.variables).catch(() => undefined);
        }
        return await onSettled?.(data, error, press.variables, result, context);
      } finally {
        // A stopped press the hook still holds for `again` keeps no ended press alive.
        const made = madeUnder.get(press);
        madeUnder.delete(press);
        made?.out();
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
  const newPress = useCallback((variables: TVariables): Press<TVariables> => {
    const press = { key: newSendKey(), variables };
    ownKeys.current.add(press.key);
    newestMade.current = press;
    madeNow(press);
    return press;
  }, []);
  const mutate = useCallback(
    (
      ...[variables, callbacks]: Parameters<
        UseMutateFunction<TData | null, DefaultError, TVariables, TContext>
      >
    ) => {
      makePress(newPress(variables as TVariables), pressCallbacks(callbacks));
    },
    [makePress, newPress]
  );
  const mutateAsync = useCallback(
    (
      ...[variables, callbacks]: Parameters<
        UseMutateAsyncFunction<TData | null, DefaultError, TVariables, TContext>
      >
    ) => makePressAsync(newPress(variables as TVariables), pressCallbacks(callbacks)),
    [makePressAsync, newPress]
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
  const newestMethod =
    newest !== undefined && mutation.error instanceof SendStoppedError
      ? methodOf(newest.variables)
      : undefined;
  const retry = useCallback(() => {
    if (newest !== undefined && !again(newest)) mutate(newest.variables);
  }, [again, mutate, newest]);
  const owns = useCallback((key: string) => ownKeys.current.has(key), []);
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
  const [retriedKeptId, setRetriedKeptId] = useState<number | undefined>(undefined);
  const retriedKeptRef = useRef<number | undefined>(undefined);
  retriedKeptRef.current = retriedKeptId;
  const retriedKeptBodyRef = useRef<unknown>(undefined);
  const retriedKeptRefusalRef = useRef<SendStoppedError | undefined>(undefined);
  const [alertedKeptId, setAlertedKeptId] = useState<number | undefined>(undefined);
  const [refusedRetry, setRefusedRetry] = useState<RefusedRetry | undefined>(undefined);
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
  const shownRefused = retries === undefined ? refusedRetry : heldRetry;

  const keptOut = (row: Write): boolean =>
    isLive(row) &&
    !own.owns(row.pressedKey) &&
    (drawnFor === undefined ? row.id === retriedKeptId : row.subject === drawnFor);

  const retried: readonly WritePick[] = retriedKeptId === undefined ? [] : [{ id: retriedKeptId }];
  const ofSubject: readonly WritePick[] | undefined =
    drawnFor === undefined ? undefined : [{ subject: drawnFor }];

  const keptPendingId = useWriteSelection(
    `kept-pending:${retriedKeptId ?? ""}:${drawnFor ?? ""}`,
    ofSubject ?? retried,
    (rows) => rows.find(keptOut)?.id
  );
  const keptPending = keptPendingId !== undefined;
  const keptPendingRequest =
    keptPendingId === undefined ? undefined : writes.requestOf(keptPendingId);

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
    const { id, refusal: held } = keptRow;
    const refusal = keptRefusal(keptRow, shownRefused);
    const keptRequest = writes.requestOf(id);
    if (refusal === undefined || keptRequest === undefined) return undefined;
    const refused = isStoppedRow(keptRow) ? undefined : held;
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
              alertedKeptRef.current = outcome.write.id;
              setAlertedKeptId(outcome.write.id);
            } else if (outcome.kind === "refused" && retriesRef.current === undefined) {
              if (onKeptRefusal !== undefined) {
                writes.supersede(outcome.write.id);
                onKeptRefusal(outcome.refusal, outcome.write);
              } else if (refusal !== undefined) {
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
