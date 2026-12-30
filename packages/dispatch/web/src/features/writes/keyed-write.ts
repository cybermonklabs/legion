import { IDEMPOTENCY_KEY_TTL_MS, retriesUnderKey } from "@legion/contracts/dispatch-api-constants";
import { IDEMPOTENCY_KEY_REUSED } from "@legion/contracts/dispatch-api-limits";
import { mayHaveReachedServer } from "@legion/contracts/http-status";

import {
  AnswerNotKeptError,
  ApiError,
  apiErrorMessage,
  busyRetryAfterMs,
  goesUnderKey,
  isKeyCommitted,
  isKeyInFlight,
  isNotOfferedYet,
  isPreconditionFailed,
  isUnauthorized,
  NetworkError,
  RequestTimeoutError,
  requestTimeoutMessage,
  type SentRequest,
  UnreadableAnswerError,
  type WriteBounds,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import { onReachable, type Reachable, routeOf } from "../../api/reachability";
import { keyMintedAt } from "../../lib/send-key";
import {
  expiredRetryNote,
  lastAnswerText,
  notConfirmedRowText,
  notConfirmedText,
  notSentRowText,
  notSentSendNote,
  notSentText,
  SEND_KIND_WORDS,
  STOPPED_SEND_WORDS,
  sameKeyRetryNote,
  secondTimeNote,
  UNKEYED_CHANGE_WORDS,
  UNKEYED_RETRY_NOTE,
} from "./write-words";

export const SEND_DEADLINE_MS = 30_000;

export const KEYED_SEND_ATTEMPT_MS = 15_000;

export const FIRST_BACKOFF_MS = 1_000;
export const MAX_BACKOFF_MS = 30_000;

export function keyExpired(key: string, now: number): boolean {
  const minted = keyMintedAt(key);
  return minted !== undefined && now - minted >= IDEMPOTENCY_KEY_TTL_MS;
}

export function keySpent(carried: SentRequest | null, key: string, now: number): boolean {
  return carried !== null && goesUnderKey(carried) && keyExpired(key, now);
}

export class SendStoppedError extends Error {
  constructor(
    message = `${STOPPED_SEND_WORDS.unconfirmed} ${sameKeyRetryNote(STOPPED_SEND_WORDS.made)}`
  ) {
    super(message);
    this.name = "SendStoppedError";
  }
}

export function unkeyedStoppedError(): SendStoppedError {
  return new SendStoppedError(
    `${notConfirmedText(UNKEYED_CHANGE_WORDS.what, UNKEYED_CHANGE_WORDS.made)} ${UNKEYED_RETRY_NOTE}`
  );
}

export function stoppedErrorFor(request: SentRequest | null): SendStoppedError {
  if (request !== null && !goesUnderKey(request)) return unkeyedStoppedError();
  return new SendStoppedError();
}

export class SendInterruptedError extends SendStoppedError {
  constructor() {
    super(notSentSendNote(SEND_KIND_WORDS.message));
    this.name = "SendInterruptedError";
  }
}

export class SendAnewError extends SendStoppedError {
  constructor(note = secondTimeNote(STOPPED_SEND_WORDS.made)) {
    super(`${STOPPED_SEND_WORDS.unconfirmed} ${note}`);
    this.name = "SendAnewError";
  }
}

export class SendExpiredError extends SendAnewError {
  constructor() {
    super(expiredRetryNote(STOPPED_SEND_WORDS.made));
    this.name = "SendExpiredError";
  }
}

export class WriteBoundError extends SendStoppedError {
  readonly boundMs: number;

  constructor(boundMs: number) {
    super(requestTimeoutMessage(boundMs));
    this.name = "WriteBoundError";
    this.boundMs = boundMs;
  }
}

export class NothingSentError extends Error {}

export class WriteDiscardedError extends Error {
  constructor() {
    super("Discarded before it was sent.");
    this.name = "WriteDiscardedError";
  }
}

export function retriesUnderItsKey(refusal: Error | undefined): boolean {
  return refusal instanceof SendStoppedError && !(refusal instanceof SendAnewError);
}

export type Unseen = "elsewhere" | "under-key";

const unseenBefore = new WeakMap<Error, Unseen>();

function refusedByItsHandler(ending: Error): ending is ApiError {
  return (
    ending instanceof ApiError &&
    !ending.beforeKey &&
    ending.code !== undefined &&
    ending.code !== IDEMPOTENCY_KEY_REUSED
  );
}

const REFUSED_EVERY_TIME: ReadonlySet<string | undefined> = new Set([
  "ALREADY_ACTIONED",
  "ASK_ANSWER_CHANGED",
  "ASK_ANSWERED",
  "ASK_APPROVAL_REVIEW",
  "ASK_CLOSED",
  "ASK_EDITED",
  "ASK_NOT_DECLINABLE",
  "ASK_NOT_OPEN",
  "ASK_RESOLVED",
  "CAP_EXCEEDED",
  "INVALID_ANSWER",
  "INVALID_ASK_BLOCK",
  "INVALID_MARKDOWN",
  "INVALID_OP",
  "ISSUE_CLOSED",
  "NOT_ANSWERER",
  "POSSIBLE_DUPLICATE",
  "PROJECTS_REQUIRED",
  "SNOOZE_INPUT",
  "SPEC_FORM",
  "TOKEN_PROJECTS_INPUT",
]);

function refusedEveryTime(refusal: unknown): refusal is ApiError {
  return (
    isPreconditionFailed(refusal) ||
    (refusal instanceof ApiError && REFUSED_EVERY_TIME.has(refusal.code))
  );
}

export function refusedForGood(refusal: unknown): refusal is ApiError {
  return refusedEveryTime(refusal) || (refusal instanceof ApiError && refusedByItsHandler(refusal));
}

export function endingOf<E>(ending: E, unseen: Unseen | undefined): E {
  if (unseen === undefined || !(ending instanceof Error)) return ending;
  return unseen === "under-key" && refusedByItsHandler(ending)
    ? ending
    : leftOpenBy(ending, unseen);
}

export function leftOpenBy<E extends Error>(ending: E, unseen: Unseen): E {
  unseenBefore.set(ending, unseen);
  return ending;
}

export function endedWithoutVerdict(refusal: unknown): boolean {
  return (
    refusal instanceof SendStoppedError || (refusal instanceof Error && unseenBefore.has(refusal))
  );
}

export function retryCanHelp(refusal: unknown): boolean {
  return !(refusedEveryTime(refusal) || (endedWithoutVerdict(refusal) && refusedForGood(refusal)));
}

export function failedWords(refusal: unknown, failed: string): string {
  return retryCanHelp(refusal) ? failed : apiErrorMessage(refusal, failed);
}

export function unseenUnderANewKey(ending: unknown): Unseen | undefined {
  return endedWithoutVerdict(ending) && !(ending instanceof SendInterruptedError)
    ? "elsewhere"
    : undefined;
}

export function refusedByDispatch(refusal: unknown): boolean {
  return refusal instanceof ApiError && !endedWithoutVerdict(refusal);
}

export interface RetryWords {
  readonly anew: string;
  readonly perhaps: string;
}

export function retryEffect(refusal: Error): "expired" | "once" | "twice" {
  if (unseenBefore.get(refusal) === "elsewhere") return "twice";
  if (retriesUnderItsKey(refusal)) return "once";
  return refusal instanceof SendExpiredError ? "expired" : "twice";
}

export function retryNote(
  keyed: boolean,
  refusal: Error,
  made: string,
  words?: RetryWords
): string {
  if (!keyed) return UNKEYED_RETRY_NOTE;
  const effect = retryEffect(refusal);
  if (effect === "once") return sameKeyRetryNote(made);
  if (words !== undefined) return retriesUnderItsKey(refusal) ? words.perhaps : words.anew;
  return effect === "expired" ? expiredRetryNote(made) : secondTimeNote(made);
}

interface PressedAgain {
  readonly method: WriteMethod;
  readonly repeatActsAgain?: boolean | undefined;
  readonly stopped: Error;
}

export type StoppedControl =
  | PressedAgain
  | (PressedAgain & { readonly again: string })
  | { readonly anew: string; readonly stopped?: Error };

function sentences(...said: readonly (string | undefined)[]): string {
  return said.filter((each) => each !== undefined).join(" ");
}

function doubtNote(what: string, made: string, stopped: Error | undefined): string {
  return sentences(
    stopped instanceof SendInterruptedError ? notSentText(what) : notConfirmedText(what, made),
    stopped instanceof ApiError ? lastAnswerText(stopped.message) : undefined
  );
}

export function stoppedWriteNote(what: string, made: string, control: StoppedControl): string {
  const doubt = doubtNote(what, made, control.stopped);
  if ("anew" in control) return sentences(doubt, control.anew);
  const { method, repeatActsAgain, stopped } = control;
  return sentences(
    doubt,
    "again" in control ? `Pressing ${control.again} again retries it.` : undefined,
    repeatActsAgain === true ? undefined : retryNote(goesUnderKey({ method }), stopped, made)
  );
}

function decidedNote(refusal: unknown, what: string, made: string, next: string): string {
  if (!endedWithoutVerdict(refusal)) return next;
  const interrupted = refusal instanceof SendInterruptedError ? { stopped: refusal } : {};
  return stoppedWriteNote(what, made, { ...interrupted, anew: next });
}

export interface EndedWrite {
  readonly error: unknown;
  readonly method: WriteMethod | undefined;
  readonly repeatActsAgain?: boolean | undefined;
}

export function stoppedNote(
  { error, method, repeatActsAgain }: EndedWrite,
  what: string,
  made: string
): string | undefined {
  if (!(error instanceof Error) || !endedWithoutVerdict(error)) return undefined;
  return method === undefined || refusedForGood(error)
    ? doubtNote(what, made, error)
    : stoppedWriteNote(what, made, { method, repeatActsAgain, stopped: error });
}

export interface WriteFailure {
  readonly message: string;
  readonly retryable: boolean;
}

export function writeFailure(
  write: EndedWrite,
  what: string,
  made: string,
  refused: string,
  decided?: string
): WriteFailure {
  return {
    message:
      decided === undefined
        ? (stoppedNote(write, what, made) ?? refused)
        : decidedNote(write.error, what, made, decided),
    retryable: retryCanHelp(write.error),
  };
}

export interface RowWrite {
  readonly keyed: boolean;
  readonly label: string;
  readonly lastAnswer?: string | undefined;
  readonly made: string;
  readonly repeatActsAgain?: boolean | undefined;
  readonly words?: RetryWords | undefined;
}

function rowRetryNote(
  { keyed, made, repeatActsAgain, words }: RowWrite,
  ending: Error
): string | undefined {
  return repeatActsAgain === true ? undefined : retryNote(keyed, ending, made, words);
}

export function notConfirmedRowNote(row: RowWrite, ending: Error): string {
  const { label, lastAnswer, made } = row;
  return sentences(
    notConfirmedRowText(label, made),
    lastAnswer === undefined ? undefined : lastAnswerText(lastAnswer),
    retryCanHelp(ending) ? rowRetryNote(row, ending) : undefined
  );
}

export function notSentRowNote(row: RowWrite, interrupted: SendInterruptedError): string {
  return sentences(notSentRowText(row.label), rowRetryNote(row, interrupted));
}

function retryAfter(
  error: unknown,
  backoff: number
): { readonly ms: number; readonly wakes: boolean; readonly grows: boolean } | undefined {
  if (
    error instanceof NetworkError ||
    error instanceof RequestTimeoutError ||
    error instanceof UnreadableAnswerError
  ) {
    return { grows: true, ms: backoff, wakes: true };
  }
  if (isUnauthorized(error)) return { grows: true, ms: backoff, wakes: false };
  if (!(error instanceof ApiError) || !retriesUnderKey(error.status, error.code)) return undefined;
  if (
    (error.status === 429 && error.retryAfterMs !== undefined) ||
    busyRetryAfterMs(error) !== undefined ||
    isKeyInFlight(error)
  ) {
    return { grows: false, ms: error.retryAfterMs ?? FIRST_BACKOFF_MS, wakes: false };
  }
  return { grows: true, ms: backoff, wakes: true };
}

function pause(
  ms: number,
  wakes: boolean,
  signal: AbortSignal | undefined,
  regained: (how: Reachable, route: string | undefined) => boolean
): Promise<boolean> {
  if (signal?.aborted === true) return Promise.resolve(false);
  const { promise, resolve } = Promise.withResolvers<boolean>();
  const startedAt = Date.now();
  let timer = setTimeout(() => end(true), ms);
  function end(tryAgain: boolean): void {
    clearTimeout(timer);
    stopWaking();
    signal?.removeEventListener("abort", stop);
    resolve(tryAgain);
  }
  function stop(): void {
    end(false);
  }
  const stopWaking = wakes
    ? onReachable((how, route) => {
        if (!regained(how, route)) return;
        clearTimeout(timer);
        const floor = Math.min(ms, FIRST_BACKOFF_MS) - (Date.now() - startedAt);
        timer = setTimeout(() => end(true), Math.max(0, floor));
      })
    : () => {};
  signal?.addEventListener("abort", stop, { once: true });
  return promise;
}

export interface KeyedWriteOptions {
  readonly carried: WriteMethod | null;
  readonly failed?: () => void;
  readonly goneIsDone?: boolean;
  readonly leftOpen?: (unseen: Unseen) => void;
  readonly login?: string;
  readonly planned?: WriteRequest;
  readonly refused?: () => void;
  readonly sent?: (request: WriteRequest) => void;
  readonly signal?: AbortSignal;
  readonly unauthorized?: () => Promise<boolean>;
  readonly unseen?: Unseen;
  readonly uploading?: (loaded: number, total: number) => void;
}

export class OneRequestPerWriteError extends Error {
  constructor(first: WriteRequest, next: WriteRequest) {
    super(`one write makes one request: ${requestWords(first)}, then ${requestWords(next)}`);
    this.name = "OneRequestPerWriteError";
  }
}

function requestWords({ ifMatch, method, path }: WriteRequest): string {
  return ifMatch === undefined ? `${method} ${path}` : `${method} ${path} If-Match ${ifMatch}`;
}

export async function writeUnderKey<T>(
  attempt: (bounds: WriteBounds) => Promise<T>,
  key: string,
  options: KeyedWriteOptions
): Promise<T | null> {
  const { carried, failed, leftOpen, login, planned, refused, sent, signal, unauthorized } =
    options;
  let backoff = FIRST_BACKOFF_MS;
  let first: WriteRequest | undefined = planned;
  let underKey: SentRequest | null = carried === null ? null : { ...planned, method: carried };
  const { goneIsDone = true } = options;
  let { unseen } = options;
  const wentUnseen = () => {
    if (unseen !== undefined || underKey === null) return;
    unseen = goesUnderKey(underKey) ? "under-key" : "elsewhere";
    leftOpen?.(unseen);
  };
  if (carried !== null) wentUnseen();
  const told = (request: WriteRequest) => {
    if (first === undefined) first = request;
    else if (
      request.method !== first.method ||
      request.path !== first.path ||
      request.ifMatch !== first.ifMatch
    ) {
      throw new OneRequestPerWriteError(first, request);
    }
    underKey = request;
    sent?.(request);
  };
  const ownRoute = (how: Reachable, route: string | undefined) =>
    how !== "answer" || (first !== undefined && route === routeOf(first.method, first.path));
  let regained = false;
  const stopListening = onReachable((how, route) => {
    if (ownRoute(how, route)) regained = true;
  });
  let unauthorizedWhileSignedIn = false;
  try {
    for (;;) {
      if (keySpent(underKey, key, Date.now())) throw endingOf(new SendExpiredError(), unseen);
      try {
        return await attempt({
          deadlineMs: KEYED_SEND_ATTEMPT_MS,
          key,
          login,
          progress: options.uploading,
          sent: told,
        });
      } catch (error) {
        if (isKeyCommitted(error) || error instanceof AnswerNotKeptError) return null;
        if (isNotOfferedYet(error) && unseen !== undefined) {
          throw endingOf(stoppedErrorFor(first ?? underKey), unseen);
        }
        const gone = goneIsDone && error instanceof ApiError && error.status === 404;
        if (gone && unseen !== undefined && first?.method === "DELETE" && !goesUnderKey(first)) {
          return null;
        }
        if (regained) {
          regained = false;
          backoff = FIRST_BACKOFF_MS;
        }
        const wait = retryAfter(error, backoff);
        if (wait === undefined) throw endingOf(error, unseen);
        const answered =
          error instanceof ApiError && !mayHaveReachedServer(error.status) && !isKeyInFlight(error);
        if (!answered) wentUnseen();
        else if (unseen === undefined) {
          underKey = null;
          refused?.();
        }
        if (isUnauthorized(error)) {
          const stillSignedIn = (await unauthorized?.()) === true;
          if (stillSignedIn && unauthorizedWhileSignedIn) {
            throw endingOf(error, unseen);
          }
          unauthorizedWhileSignedIn = stillSignedIn;
        } else {
          unauthorizedWhileSignedIn = false;
        }
        failed?.();
        if (!(await pause(wait.ms, wait.wakes, signal, ownRoute))) {
          const stopped = new SendStoppedError();
          if (answered && unseen === undefined) stopped.cause = error;
          throw endingOf(stopped, unseen);
        }
        if (wait.grows) backoff = Math.min(backoff * 2, MAX_BACKOFF_MS);
      }
    }
  } finally {
    stopListening();
  }
}
