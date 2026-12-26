import { IDEMPOTENCY_KEY_TTL_MS, retriesUnderKey } from "@legion/contracts/dispatch-api-constants";
import { mayHaveReachedServer } from "@legion/contracts/http-status";

import {
  AnswerNotKeptError,
  ApiError,
  busyRetryAfterMs,
  goesUnderKey,
  INBOX_MUTE_PATH,
  isKeyCommitted,
  isKeyInFlight,
  isNotOfferedYet,
  isUnauthorized,
  NetworkError,
  RequestTimeoutError,
  requestTimeoutMessage,
  UnreadableAnswerError,
  type WriteBounds,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import { onReachable, type Reachable, routeOf } from "../../api/reachability";
import { keyMintedAt } from "../../lib/send-key";
import {
  expiredRetryNote,
  notConfirmedRowText,
  notConfirmedText,
  notSentRowText,
  notSentSendNote,
  notSentText,
  SEND_KIND_WORDS,
  STOPPED_SEND_WORDS,
  sameKeyRetryNote,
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

export function keySpent(carried: WriteMethod | null, key: string, now: number): boolean {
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

export function stoppedErrorFor(method: WriteMethod | null): SendStoppedError {
  if (method !== null && !goesUnderKey(method)) return unkeyedStoppedError();
  return new SendStoppedError();
}

export class SendInterruptedError extends SendStoppedError {
  constructor() {
    super(notSentSendNote(SEND_KIND_WORDS.message));
    this.name = "SendInterruptedError";
  }
}

export class SendExpiredError extends SendStoppedError {
  constructor() {
    super(`${STOPPED_SEND_WORDS.unconfirmed} ${expiredRetryNote(STOPPED_SEND_WORDS.made)}`);
    this.name = "SendExpiredError";
  }
}

export const EXPIRED_INBOX_MUTE_NOTE =
  "The mute is still unconfirmed. Its request key expired. Check Done before trying again from the current thread.";

export function isExpiredInboxMute(path: string | undefined, refusal: unknown): boolean {
  return path === INBOX_MUTE_PATH && refusal instanceof SendExpiredError;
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
  return refusal instanceof SendStoppedError && !(refusal instanceof SendExpiredError);
}

const refusedAfterUnanswered = new WeakSet<ApiError>();

export function refusedByDispatch(refusal: unknown): boolean {
  return refusal instanceof ApiError && !refusedAfterUnanswered.has(refusal);
}

export function endedWithoutVerdict(refusal: unknown): boolean {
  return (
    refusal instanceof SendStoppedError ||
    (refusal instanceof ApiError && !refusedByDispatch(refusal))
  );
}

function endingAfter(error: unknown, unseen: boolean): unknown {
  if (unseen && error instanceof ApiError) refusedAfterUnanswered.add(error);
  return error;
}

export function retryNote(keyed: boolean, refusal: Error, made: string): string {
  if (!keyed) {
    return UNKEYED_RETRY_NOTE;
  }
  return retriesUnderItsKey(refusal) ? sameKeyRetryNote(made) : expiredRetryNote(made);
}

export type StoppedControl =
  | { readonly method: WriteMethod; readonly stopped: SendStoppedError }
  | { readonly again: string; readonly method: WriteMethod; readonly stopped: SendStoppedError }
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
  const note = retryNote(goesUnderKey(control.method), control.stopped, made);
  return `${lead}${pressed} ${note}`;
}

export interface RowWrite {
  readonly keyed: boolean;
  readonly label: string;
  readonly made: string;
}

export function notConfirmedRowNote(
  { keyed, label, made }: RowWrite,
  stopped: SendStoppedError
): string {
  return `${notConfirmedRowText(label, made)} ${retryNote(keyed, stopped, made)}`;
}

export function notSentRowNote(
  { keyed, label, made }: RowWrite,
  interrupted: SendInterruptedError
): string {
  return `${notSentRowText(label)} ${retryNote(keyed, interrupted, made)}`;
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
  readonly login?: string;
  readonly planned?: WriteRequest;
  readonly sent?: (request: WriteRequest) => void;
  readonly signal?: AbortSignal;
  readonly unauthorized?: () => Promise<boolean>;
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
  { carried, failed, login, planned, sent, signal, unauthorized, uploading }: KeyedWriteOptions
): Promise<T | null> {
  let backoff = FIRST_BACKOFF_MS;
  let first: WriteRequest | undefined = planned;
  let underKey: WriteMethod | null = carried;
  let unanswered = false;
  const told = (request: WriteRequest) => {
    if (first === undefined) first = request;
    else if (
      request.method !== first.method ||
      request.path !== first.path ||
      request.ifMatch !== first.ifMatch
    ) {
      throw new OneRequestPerWriteError(first, request);
    }
    underKey = request.method;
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
      if (keySpent(underKey, key, Date.now())) throw new SendExpiredError();
      try {
        return await attempt({
          deadlineMs: KEYED_SEND_ATTEMPT_MS,
          key,
          login,
          progress: uploading,
          sent: told,
        });
      } catch (error) {
        if (isKeyCommitted(error) || error instanceof AnswerNotKeptError) return null;
        if (error instanceof ApiError && error.status === 503 && error.code === "INBOX_MUTE_HELD") {
          throw unanswered || carried !== null ? stoppedErrorFor(first?.method ?? underKey) : error;
        }
        if (isNotOfferedYet(error) && (unanswered || carried !== null)) {
          throw stoppedErrorFor(first?.method ?? underKey);
        }
        const gone = error instanceof ApiError && error.status === 404;
        if (gone && unanswered && first?.method === "DELETE") return null;
        if (regained) {
          regained = false;
          backoff = FIRST_BACKOFF_MS;
        }
        const wait = retryAfter(error, backoff);
        if (wait === undefined) throw endingAfter(error, unanswered || carried !== null);
        if (isUnauthorized(error)) {
          const stillSignedIn = (await unauthorized?.()) === true;
          if (stillSignedIn && unauthorizedWhileSignedIn) {
            throw endingAfter(error, unanswered || carried !== null);
          }
          unauthorizedWhileSignedIn = stillSignedIn;
        } else {
          unauthorizedWhileSignedIn = false;
        }
        failed?.();
        unanswered ||= !(error instanceof ApiError) || mayHaveReachedServer(error.status);
        if (!(await pause(wait.ms, wait.wakes, signal, ownRoute))) throw new SendStoppedError();
        if (wait.grows) backoff = Math.min(backoff * 2, MAX_BACKOFF_MS);
      }
    }
  } finally {
    stopListening();
  }
}
