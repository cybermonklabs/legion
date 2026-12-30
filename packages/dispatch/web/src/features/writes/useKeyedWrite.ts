import {
  type DefaultError,
  type MutateOptions,
  type MutationFunctionContext,
  type QueryKey,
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
import {
  type EndReadHold,
  holdBackReads,
  notingReads,
  type ReadHold,
} from "../../api/query-client";
import { pressOfWrite, pressWriteOut, type WritePress } from "../../components/focus-place";
import { newSendKey } from "../../lib/send-key";
import {
  decidedNote,
  endedWithoutVerdict,
  refusedByDispatch,
  refusedByItsHandler,
  retriesUnderItsKey,
  SendStoppedError,
  stoppedWriteNote,
  type Unseen,
  unseenUnderANewKey,
} from "./keyed-write";
import { useStableMutationOptions } from "./stable-mutation-options";
import type { WritePick } from "./write-groups";
import {
  endingLeftOpen,
  isLive,
  plainWrite,
  useWriteSelection,
  useWrites,
  type Write,
  type WriteKind,
  type Writes,
} from "./write-store";
import { lastAnswerText } from "./write-words";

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
  readonly onEndedElsewhere?: (variables: TVariables, refusal?: Error) => void;
  readonly reread?: (variables: TVariables) => Promise<unknown>;
  readonly rereads?: (variables: TVariables) => QueryKey;
  readonly keyed?: false;
  readonly stored?: false;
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

function refusedRow(writes: Writes, id: number | undefined) {
  const row = id === undefined ? undefined : writes.picked({ id })[0];
  return row?.status === "refused" ? row : undefined;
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

const madeUnder = new WeakMap<object, { readonly press: WritePress; readonly out: () => void }>();

function madeNow(made: object): void {
  const press = pressOfWrite();
  madeUnder.set(made, { out: pressWriteOut(press), press });
}

const landingReads = new WeakMap<MutationFunctionContext, Promise<void>[]>();

function noteLanding<T>(context: MutationFunctionContext, callback: () => T): T {
  const reads = landingReads.get(context) ?? [];
  landingReads.set(context, reads);
  return notingReads(context.client, reads, callback);
}

export interface KeyedPress<TVariables> {
  readonly variables: TVariables;
}

interface Press<TVariables> extends KeyedPress<TVariables> {
  readonly key: string;
  readonly row: number | undefined;
  readonly unseen: Unseen | undefined;
}

interface FailedPress<TVariables> {
  readonly ending: Error;
  readonly press: Press<TVariables>;
  readonly row: number | undefined;
}

interface EndedElsewhere<TVariables> {
  readonly press: Press<TVariables>;
  readonly pressedKey: string;
  readonly refusal: Error;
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
  readonly retryOf: (variables: TVariables, ending: Error) => void;
  readonly anew: (variables: TVariables, ending: Error | null | undefined) => void;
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

export function endedUnseen<
  W extends { readonly error: unknown; readonly method: WriteMethod | undefined },
>(write: W): write is W & { readonly error: Error; readonly method: WriteMethod } {
  return (
    write.error instanceof Error && endedWithoutVerdict(write.error) && write.method !== undefined
  );
}

export function stoppedNote<
  W extends { readonly error: unknown; readonly method: WriteMethod | undefined },
>(write: W, what: string, made: string): string | undefined {
  if (!endedUnseen(write)) return undefined;
  const { error, method } = write;
  return refusedByItsHandler(error)
    ? decidedNote(error, what, made, lastAnswerText(error.message))
    : stoppedWriteNote(what, made, { method, stopped: error });
}

export interface WriteFailure {
  readonly message: string;
  readonly retryable: boolean;
}

export function writeFailure<
  W extends { readonly error: unknown; readonly method: WriteMethod | undefined },
>(write: W, what: string, made: string, refused: string): WriteFailure {
  const doubted = stoppedNote(write, what, made);
  return {
    message: doubted ?? refused,
    retryable:
      doubted === undefined || !(write.error instanceof Error && refusedByItsHandler(write.error)),
  };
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
  onEndedElsewhere,
  onError,
  onKeptError,
  onKeptSuccess,
  onMutate,
  onSettled,
  onSuccess,
  refreshesUnanswered,
  request,
  reread,
  rereads,
  stored,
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
  const failed = useRef<readonly FailedPress<TVariables>[]>([]);
  const newestMade = useRef<Press<TVariables> | undefined>(undefined);
  const [unanswered, setUnanswered] = useState<UnansweredLanding<TVariables> | undefined>(
    undefined
  );
  const [elsewhere, setElsewhere] = useState<readonly EndedElsewhere<TVariables>[]>([]);
  const forgetUnanswered = useCallback(() => setUnanswered(undefined), []);
  const methodOf = (variables: TVariables): WriteMethod =>
    request !== undefined
      ? request(variables).method
      : typeof method === "function"
        ? method(variables)
        : method;
  const mutationOptions = useStableMutationOptions<
    TData | null,
    DefaultError,
    Press<TVariables>,
    TContext
  >({
    ...options,
    mutationFn: (press) => {
      const { key, unseen, variables } = press;
      let { row } = press;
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
        onRow: (id: number) => {
          row = id;
        },
        presentation: "indicator",
        press: madeUnder.get(press)?.press,
        refreshesUnanswered: refreshesUnanswered?.(variables),
        rereads: rereads?.(variables),
        stored,
        subject: subject?.(variables),
        unseen,
      } as const;
      const start = (): Promise<TData | null> => {
        const retried =
          row === undefined
            ? undefined
            : writes.awaitRetry<TData>(row, madeUnder.get(press)?.press);
        if (retried !== undefined) return retried;
        const refused = refusedRow(writes, row);
        const takesPlaceOf = refused?.claimed === false ? refused.id : undefined;
        if (request !== undefined) {
          return writes.run({
            ...spec,
            request: request(variables),
            takesPlaceOf,
            target: target(variables),
            write: write === undefined ? undefined : (bounds) => write(variables, bounds),
          });
        }
        return writes.run({
          ...spec,
          method: methodOf(variables),
          takesPlaceOf,
          write: (bounds) => write(variables, bounds),
        });
      };
      const fail = (error: unknown): never => {
        const left = refusedRow(writes, row)?.id;
        if (error instanceof Error && (left !== undefined || retriesUnderItsKey(error))) {
          failed.current = [{ ending: error, press, row: left }, ...failed.current];
        }
        throw error;
      };
      try {
        return start().then((answer) => {
          if (answer === null) setUnanswered({ at: Date.now(), variables });
          return answer;
        }, fail);
      } catch (error) {
        return fail(error);
      }
    },
    networkMode: "always",
    onError:
      onError &&
      ((error, press, result, context) =>
        noteLanding(context, () => onError(error, press.variables, result, context))),
    onMutate: onMutate && ((press, context) => onMutate(press.variables, context)),
    onSettled: async (data, error, press, result, context) => {
      const mayHaveLanded =
        error === null || endingLeftOpen({ refusal: error }, kind?.mayHaveLanded);
      try {
        if (reread !== undefined && mayHaveLanded) {
          await noteLanding(context, () => reread(press.variables)).catch(() => undefined);
        }
        return await noteLanding(context, () =>
          onSettled?.(data, error, press.variables, result, context)
        );
      } finally {
        const made = madeUnder.get(press);
        madeUnder.delete(press);
        const reads = mayHaveLanded ? (landingReads.get(context) ?? []) : [];
        if (reads.length === 0) made?.out();
        else void Promise.all(reads).then(made?.out);
      }
    },
    onSuccess:
      onSuccess &&
      ((data, press, result, context) =>
        noteLanding(context, () => onSuccess(data, press.variables, result, context))),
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
              return noteLanding(context, () =>
                onSuccess?.(data, press.variables, result, context)
              );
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
              return noteLanding(context, () => onError?.(error, press.variables, result, context));
            } finally {
              endHold(context, refusedByDispatch(error));
            }
          },
        }),
  });
  const mutation = useMutation(mutationOptions);
  const { mutate: makePress, mutateAsync: makePressAsync } = mutation;
  const noted = useCallback((press: Press<TVariables>): Press<TVariables> => {
    ownKeys.current.add(press.key);
    newestMade.current = press;
    madeNow(press);
    return press;
  }, []);
  const newPress = useCallback(
    (variables: TVariables, ending?: Error | null): Press<TVariables> =>
      noted({
        key: newSendKey(),
        row: undefined,
        unseen: unseenUnderANewKey(ending),
        variables,
      }),
    [noted]
  );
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
      failed.current.find(
        ({ ending, press }) => retriesUnderItsKey(ending) && wanted(press.variables)
      )?.press,
    []
  );
  const pressAgain = useCallback(
    (before: FailedPress<TVariables>) => {
      failed.current = failed.current.filter((each) => each !== before);
      const { ending, press } = before;
      const row = before.row === undefined ? undefined : writes.picked({ id: before.row })[0];
      const refusal = row?.status === "refused" ? row.refusal : ending;
      const underItsKey = (row !== undefined && isLive(row)) || retriesUnderItsKey(refusal);
      makePress(
        noted({
          key: underItsKey ? (row?.pressedKey ?? press.key) : newSendKey(),
          row: row?.id,
          unseen: underItsKey ? (row ?? press).unseen : unseenUnderANewKey(refusal),
          variables: press.variables,
        })
      );
    },
    [makePress, noted, writes]
  );
  const again = useCallback(
    (press: KeyedPress<TVariables>) => {
      const before = failed.current.find(
        (each) => each.press === press && retriesUnderItsKey(each.ending)
      );
      if (before === undefined) return false;
      pressAgain(before);
      return true;
    },
    [pressAgain]
  );
  const anew = useCallback(
    (variables: TVariables, ending: Error | null | undefined) =>
      makePress(newPress(variables, ending)),
    [makePress, newPress]
  );
  const retryOf = useCallback(
    (variables: TVariables, ending: Error) => {
      const before = failed.current.find(
        (each) => each.ending === ending && each.press.variables === variables
      );
      if (before === undefined) anew(variables, ending);
      else pressAgain(before);
    },
    [anew, pressAgain]
  );
  const newest = mutation.variables;
  const later = mutation.isError ? elsewhere.find(({ press }) => press === newest) : undefined;
  const newestEnding = later === undefined ? mutation.error : later.refusal;
  const newestMethod =
    newest !== undefined && endedWithoutVerdict(newestEnding)
      ? methodOf(newest.variables)
      : undefined;
  const retry = useCallback(() => {
    if (newest === undefined) return;
    const before = failed.current.find(({ press }) => press === newest);
    if (before === undefined) anew(newest.variables, newestEnding);
    else pressAgain(before);
  }, [anew, newest, newestEnding, pressAgain]);
  const owns = useCallback((key: string) => ownKeys.current.has(key), []);
  const lateKey = later?.pressedKey ?? newest?.key;
  const subjectWrites = useSubjectWrites<TData>({
    drawnFor,
    onKeptError,
    onKeptSuccess,
    own: {
      lateName: [lateKey ?? "", ...elsewhere.map(({ pressedKey }) => pressedKey)].join(":"),
      lateOf: (row) => (lateKey !== undefined && row.pressedKey === lateKey ? true : undefined),
      lateWrites: lateKey === undefined ? [] : [{ pressedKey: lateKey }],
      owns,
    },
  });

  const { reset } = mutation;
  const onEndedElsewhereRef = useRef(onEndedElsewhere);
  onEndedElsewhereRef.current = onEndedElsewhere;
  useEffect(
    () =>
      writes.onOutcome((outcome) => {
        const { write } = outcome;
        const over = failed.current.find(({ row }) => row === write.id);
        if (over === undefined) return;
        const { press } = over;
        if (outcome.kind !== "refused") {
          failed.current = failed.current.filter((each) => each !== over);
          if (press === newestMade.current) reset();
          onEndedElsewhereRef.current?.(press.variables);
          return;
        }
        if (refusedRow(writes, write.id) === undefined) return;
        const { refusal } = outcome;
        failed.current = failed.current.map((each) =>
          each === over ? { ...over, ending: refusal } : each
        );
        ownKeys.current.add(write.pressedKey);
        setElsewhere((before) => [
          { press, pressedKey: write.pressedKey, refusal },
          ...before.filter((each) => each.press !== press),
        ]);
        onEndedElsewhereRef.current?.(press.variables, refusal);
      }),
    [reset, writes]
  );
  return {
    ...mutation,
    ...subjectWrites,
    again,
    anew,
    error: newestEnding,
    forgetUnanswered,
    method: newestMethod,
    mutate,
    mutateAsync,
    owns,
    retry,
    retryOf,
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
    `kept:${own.lateName}:${drawnFor ?? ""}:${shownRefused?.id ?? ""}`,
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
