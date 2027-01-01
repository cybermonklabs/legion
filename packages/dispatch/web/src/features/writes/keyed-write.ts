import {
  IDEMPOTENCY_KEY_TTL_MS,
  ISSUE_CHECKS_UNREADABLE,
  retriesUnderKey,
} from "@legion/contracts/dispatch-api-constants";
import { IDEMPOTENCY_KEY_REUSED } from "@legion/contracts/dispatch-api-limits";
import { mayHaveReachedServer } from "@legion/contracts/http-status";

import {
  AnswerNotKeptError,
  ApiError,
  alwaysUnderKey,
  busyRetryAfterMs,
  goesUnderKey,
  isKeyCommitted,
  isKeyInFlight,
  isNotOfferedYet,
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
import { repeatFoundItGone } from "../../api/delete-routes";
import { onReachable, type Reachable, routeOf } from "../../api/reachability";
import { keyMintedAt } from "../../lib/send-key";
import {
  EXPIRED_CHANGE_NOTE,
  expiredRetryNote,
  notConfirmedRowText,
  notConfirmedText,
  notSentRowText,
  notSentSendNote,
  notSentText,
  SAME_KEY_CHANGE_NOTE,
  SECOND_CHANGE_NOTE,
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

const UNCONFIRMED_CHANGE = notConfirmedText(UNKEYED_CHANGE_WORDS.what, UNKEYED_CHANGE_WORDS.made);

export function stoppedErrorFor(request: SentRequest | null): SendStoppedError {
  if (request === null || alwaysUnderKey(request.method)) return new SendStoppedError();
  if (!goesUnderKey(request)) {
    return new SendStoppedError(`${UNCONFIRMED_CHANGE} ${UNKEYED_RETRY_NOTE}`);
  }
  return new SendStoppedError(`${UNCONFIRMED_CHANGE} ${SAME_KEY_CHANGE_NOTE}`);
}

export class SendInterruptedError extends SendStoppedError {
  constructor() {
    super(notSentSendNote(SEND_KIND_WORDS.message));
    this.name = "SendInterruptedError";
  }
}

export class SendAnewError extends SendStoppedError {
  constructor(
    note = secondTimeNote(STOPPED_SEND_WORDS.made),
    lead: string = STOPPED_SEND_WORDS.unconfirmed
  ) {
    super(`${lead} ${note}`);
    this.name = "SendAnewError";
  }
}

export class SendExpiredError extends SendAnewError {
  constructor(request: SentRequest | null = null) {
    if (request === null || alwaysUnderKey(request.method)) {
      super(expiredRetryNote(STOPPED_SEND_WORDS.made));
    } else super(EXPIRED_CHANGE_NOTE, UNCONFIRMED_CHANGE);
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
const endedUnderKey = new WeakSet<Error>();

export function isKeyOfAnotherRequest(error: unknown): boolean {
  return error instanceof ApiError && error.code === IDEMPOTENCY_KEY_REUSED;
}

function refusedByItsHandler(ending: Error): boolean {
  return ending instanceof ApiError && !ending.beforeKey && ending.code !== undefined;
}

export function endingOf<E>(ending: E, unseen: Unseen | undefined, request: SentRequest | null): E {
  if (!(ending instanceof Error)) return ending;
  endingOfRequest(ending, request);
  return unseen === undefined || (unseen === "under-key" && refusedByItsHandler(ending))
    ? ending
    : leftOpenBy(ending, unseen);
}

export function endingOfRequest<E extends Error>(ending: E, request: SentRequest | null): E {
  if (request !== null && goesUnderKey(request)) endedUnderKey.add(ending);
  return ending;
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

export function mayStandUnderAnotherKey(refusal: Error): boolean {
  return unseenBefore.get(refusal) === "elsewhere";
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

export function retryNote(
  keyed: boolean,
  refusal: Error,
  made: string,
  words?: RetryWords,
  change = false
): string {
  if (!keyed) return UNKEYED_RETRY_NOTE;
  const [sameKey, expired, second] =
    change && words === undefined
      ? [SAME_KEY_CHANGE_NOTE, EXPIRED_CHANGE_NOTE, SECOND_CHANGE_NOTE]
      : [sameKeyRetryNote(made), expiredRetryNote(made), secondTimeNote(made)];
  const elsewhere = mayStandUnderAnotherKey(refusal);
  if (retriesUnderItsKey(refusal)) return elsewhere ? (words?.perhaps ?? second) : sameKey;
  if (words !== undefined) return words.anew;
  return refusal instanceof SendExpiredError && !elsewhere ? expired : second;
}

export type StoppedControl =
  | { readonly method: WriteMethod; readonly stopped: Error }
  | { readonly again: string; readonly method: WriteMethod; readonly stopped: Error }
  | { readonly anew: string; readonly stopped?: SendStoppedError };

export function stoppedWriteNote(what: string, made: string, control: StoppedControl): string {
  const lead =
    control.stopped instanceof SendInterruptedError
      ? notSentText(what)
      : notConfirmedText(what, made);
  if ("anew" in control) {
    return `${lead} ${control.anew}`;
  }
  const pressed = "again" in control ? ` Pressing ${control.again} again retries it.` : "";
  const change = !alwaysUnderKey(control.method);
  const keyed =
    !change || control.stopped instanceof SendExpiredError || endedUnderKey.has(control.stopped);
  const note = retryNote(keyed, control.stopped, made, undefined, change);
  return `${lead}${pressed} ${note}`;
}

export interface RowWrite {
  readonly change?: boolean;
  readonly keyed: boolean;
  readonly label: string;
  readonly lastAnswer?: string | undefined;
  readonly made: string;
  readonly words?: RetryWords | undefined;
}

export function notConfirmedRowAnswer({
  label,
  lastAnswer,
  made,
}: Pick<RowWrite, "label" | "lastAnswer" | "made">): string {
  const last = lastAnswer === undefined ? "" : ` Dispatch's last answer: "${lastAnswer}".`;
  return `${notConfirmedRowText(label, made)}${last}`;
}

export function notConfirmedRowNote(row: RowWrite, ending: Error): string {
  const { change, keyed, made, words } = row;
  return `${notConfirmedRowAnswer(row)} ${retryNote(keyed, ending, made, words, change)}`;
}

export function notSentRowNote(
  { change, keyed, label, made, words }: RowWrite,
  interrupted: SendInterruptedError
): string {
  return `${notSentRowText(label)} ${retryNote(keyed, interrupted, made, words, change)}`;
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
  if (
    !(error instanceof ApiError) ||
    (error.status === 503 && error.code === ISSUE_CHECKS_UNREADABLE) ||
    !retriesUnderKey(error.status, error.code)
  ) {
    return undefined;
  }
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

const SIGN_IN_UNAVAILABLE = "SIGNIN_UNAVAILABLE";

export class SignInEndedError extends Error {
  constructor(cause: unknown) {
    super("The sign-in ended before Dispatch saved the write.", { cause });
    this.name = "SignInEndedError";
  }
}

function endsSignIn(error: unknown): boolean {
  return (
    isUnauthorized(error) ||
    (error instanceof ApiError && error.status === 503 && error.code === SIGN_IN_UNAVAILABLE)
  );
}

export interface KeyedWriteOptions {
  readonly carried: SentRequest | null;
  readonly signInEnds?: boolean;
  readonly failed?: () => void;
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
  let underKey: SentRequest | null = carried;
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
      if (keySpent(underKey, key, Date.now()))
        throw endingOf(new SendExpiredError(underKey), unseen, underKey);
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
        if (isKeyOfAnotherRequest(error)) {
          unseen = "elsewhere";
          leftOpen?.(unseen);
        }
        if (isNotOfferedYet(error) && unseen !== undefined) {
          throw endingOf(stoppedErrorFor(first ?? underKey), unseen, first ?? underKey);
        }
        if (options.signInEnds === true && endsSignIn(error)) {
          throw endingOf(new SignInEndedError(error), unseen, first ?? underKey);
        }
        if (
          unseen !== undefined &&
          first?.method === "DELETE" &&
          error instanceof ApiError &&
          repeatFoundItGone(first.path, error)
        ) {
          return null;
        }
        if (regained) {
          regained = false;
          backoff = FIRST_BACKOFF_MS;
        }
        const wait = retryAfter(error, backoff);
        if (wait === undefined) throw endingOf(error, unseen, first ?? underKey);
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
            throw endingOf(error, unseen, first ?? underKey);
          }
          unauthorizedWhileSignedIn = stillSignedIn;
        } else {
          unauthorizedWhileSignedIn = false;
        }
        failed?.();
        if (!(await pause(wait.ms, wait.wakes, signal, ownRoute))) {
          const stopped = stoppedErrorFor(first ?? underKey);
          if (answered && unseen === undefined) stopped.cause = error;
          throw endingOf(stopped, unseen, first ?? underKey);
        }
        if (wait.grows) backoff = Math.min(backoff * 2, MAX_BACKOFF_MS);
      }
    }
  } finally {
    stopListening();
  }
}
