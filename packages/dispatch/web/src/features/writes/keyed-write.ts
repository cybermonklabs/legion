import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { pageRetriesUnderKey } from "@legion/contracts/dispatch-api-limits";
import { mayHaveReachedServer } from "@legion/contracts/http-status";

import {
  AnswerNotKeptError,
  ApiError,
  busyRetryAfterMs,
  goesUnderKey,
  isKeyCommitted,
  isKeyInFlight,
  isNoRoute,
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

/**
 * How long a write may go unanswered before the page says so: past it the write is late, still
 * being tried under its key, and the reader may stop it. A composer also lets go of what it holds
 * the reader to - a host's Back, Escape or Collapse thread - at this point, since a request the
 * server never answers would hold them for good.
 */
export const SEND_DEADLINE_MS = 30_000;

/** How long one attempt of a write may go silent - no piece of its body sent, no piece of its
 *  answer received - before it is given up and made again under the same key. A write that keeps
 *  moving, a large upload on a slow line, is never cut off; Dispatch finishes a write whose
 *  attempt was given up, so the attempt after it is answered `409 KEY_IN_FLIGHT`, then with the
 *  first's answer. */
export const KEYED_SEND_ATTEMPT_MS = 15_000;

/** The wait before a write's first retry, doubling after each attempt that ends without Dispatch's
 *  verdict, up to `MAX_BACKOFF_MS`; it starts over only once the page learns Dispatch can be
 *  reached again on the write's own route (`reachability.ts`), never because Dispatch answered
 *  something else meanwhile. */
export const FIRST_BACKOFF_MS = 1_000;
export const MAX_BACKOFF_MS = 30_000;

/**
 * Whether Dispatch has forgotten `key` by `now`: the key was minted `IDEMPOTENCY_KEY_TTL_MS` ago
 * or longer, so a request under it is a new write to Dispatch rather than a repeat of the first.
 *
 * False for a key that carries no mint time (`keyMintedAt`) - every key minted before the release
 * that mints v7 keys. Those keys keep today's behaviour: Dispatch forgets them, and the page
 * cycles them within one key lifetime of a deploy, where calling them spent would mint a new key
 * for a write Dispatch may already have done - the duplicate this check exists to prevent.
 */
export function keyExpired(key: string, now: number): boolean {
  const minted = keyMintedAt(key);
  return minted !== undefined && now - minted >= IDEMPOTENCY_KEY_TTL_MS;
}

/**
 * Whether `key` is spent by `now`: a request has already gone out under it, that request is one
 * that goes under its key (`goesUnderKey`), and Dispatch has forgotten the key (`keyExpired`).
 * Another request under a spent key would be a second write of the person's action rather than
 * a repeat of the first, which is why no attempt may go out under one.
 *
 * `carried` is what the key has carried: the method of an attempt that went out under it, or
 * `null` where none has. A key that has carried nothing is never spent however old it is -
 * Dispatch has never seen it, so there is nothing under it a request now would repeat - and a
 * key whose request was a `PUT` or a `DELETE` is never spent either, since neither sends a key
 * and making one again is the same change however late.
 *
 * This is the one place that question is answered, and both askers are told the same fact: the
 * store keeps what each key has carried (`Writes` `#carried`, kept with the write as
 * `KeptWrite.carried` and read back after a reload). The retry loop asks it before each attempt
 * (`writeUnderKey`, from what it is told the key has carried and from its own attempts) and a
 * kept refusal asks it of the same record (`refusalFrom`). Neither decides on its own, so the
 * two cannot answer the same write differently.
 */
export function keySpent(carried: WriteMethod | null, key: string, now: number): boolean {
  return carried !== null && goesUnderKey(carried) && keyExpired(key, now);
}

/** A write that stopped trying before Dispatch confirmed it: the reader pressed Stop trying, or a
 *  reload interrupted it after a request of it went out, longer ago than `KEPT_SEND_RESUME_MS`
 *  (`refusalFrom`), which ends it as Stop trying would. Not Dispatch's refusal: the write may have
 *  reached it, and a Retry under the same key is answered with what that first one did rather
 *  than done a second time - within the key's lifetime (`sameKeyRetryNote`). */
export class SendStoppedError extends Error {
  constructor(
    message = `${STOPPED_SEND_WORDS.unconfirmed} ${sameKeyRetryNote(STOPPED_SEND_WORDS.made)}`
  ) {
    super(message);
    this.name = "SendStoppedError";
  }
}

/** The `SendStoppedError` of an unkeyed write (`PUT` or `DELETE`) that ended without Dispatch's
 *  verdict after its request went out (`refusalFrom`): the change may have been made
 *  (`UNKEYED_CHANGE_WORDS`), and its Retry makes the same change again rather than asking under a
 *  key, which it sends none of (`UNKEYED_RETRY_NOTE`). */
export function unkeyedStoppedError(): SendStoppedError {
  return new SendStoppedError(
    `${notConfirmedText(UNKEYED_CHANGE_WORDS.what, UNKEYED_CHANGE_WORDS.made)} ${UNKEYED_RETRY_NOTE}`
  );
}

/** The `SendStoppedError` of a write that ended without Dispatch's verdict after a request of it
 *  went out as `method`: an unkeyed write (`PUT` or `DELETE`) says the change may have been made
 *  and promises no same-key Retry (`unkeyedStoppedError`), while a keyed write, or one nothing is
 *  known to have gone out of (`null`), keeps the keyed wording. A reload's rebuilt refusal
 *  (`refusalFrom`) and the retry loop's own end after a rolling release (`writeUnderKey`) both
 *  say it so. */
export function stoppedErrorFor(method: WriteMethod | null): SendStoppedError {
  if (method !== null && !goesUnderKey(method)) return unkeyedStoppedError();
  return new SendStoppedError();
}

/** A write a reload interrupted longer ago than `KEPT_SEND_RESUME_MS` (`write-storage.ts`) before
 *  any request of it went out under its key (`refusalFrom`, `carried === null`), which the page
 *  does not make again on its own: the reader may no longer mean it. Nothing of it reached
 *  Dispatch, so it says it was not sent, in a message's words (`notSentSendNote`). One a reload
 *  interrupted after its request went out may have landed, and comes back as a plain
 *  `SendStoppedError` instead, or `SendExpiredError` once its key is spent. It stopped as a
 *  stopped write does, so it offers what a stopped write offers - a Retry under the same key, and
 *  Discard. */
export class SendInterruptedError extends SendStoppedError {
  constructor() {
    super(notSentSendNote(SEND_KIND_WORDS.message));
    this.name = "SendInterruptedError";
  }
}

/** A write whose key Dispatch no longer holds (`keyExpired`): it was minted at least
 *  `IDEMPOTENCY_KEY_TTL_MS` ago, so no attempt under it would be a repeat of the first - Dispatch
 *  would run it as a new write. It ends as a stopped write does, so it offers what a stopped
 *  write offers - Retry and Discard - and that Retry goes under a new key
 *  (`retriesUnderItsKey`). */
export class SendExpiredError extends SendStoppedError {
  constructor() {
    super(`${STOPPED_SEND_WORDS.unconfirmed} ${expiredRetryNote(STOPPED_SEND_WORDS.made)}`);
    this.name = "SendExpiredError";
  }
}

/** A quiet write that went unconfirmed for the bound its press set (`WriteSpec.endsAfterMs`),
 *  measured from the press: the store let it go there, starts no attempt of it after, and reads
 *  no answer to one still out. It names the bound (`boundMs`), in the words of an attempt
 *  Dispatch went silent on (`requestTimeoutMessage`). Not Dispatch's refusal: the write may have
 *  reached it, as a stopped one may. */
export class WriteBoundError extends SendStoppedError {
  readonly boundMs: number;

  constructor(boundMs: number) {
    super(requestTimeoutMessage(boundMs));
    this.name = "WriteBoundError";
    this.boundMs = boundMs;
  }
}

/** A write the reader discarded while it waited its turn behind another, before any attempt of it
 *  went out: it was never sent, so nothing of it reached Dispatch. */
export class WriteDiscardedError extends Error {
  constructor() {
    super("Discarded before it was sent.");
    this.name = "WriteDiscardedError";
  }
}

/**
 * Whether a Retry of a write `refusal` ended goes under the write's own key. A refusal Dispatch
 * gave - any 4xx it answered - is its verdict on that key, which it would replay to the same key
 * for a day, so a Retry is the person's new action under a key of its own. A write that ended
 * without a verdict - stopped, or interrupted by a reload - may have landed, so its Retry asks
 * again under the same key, and Dispatch answers it with what the first one did. A write whose
 * key ran out (`SendExpiredError`) is the one of those that does not: Dispatch has forgotten the
 * key, so a request under it is a new write rather than a repeat of the first, and the Retry goes
 * under a new key, as it would after Dispatch's own verdict.
 */
export function retriesUnderItsKey(refusal: Error | undefined): boolean {
  return refusal instanceof SendStoppedError && !(refusal instanceof SendExpiredError);
}

/** The refusals `writeUnderKey` ended a write with after an attempt of that write that may have
 *  landed unseen (`refusedByDispatch`). */
const refusedAfterUnanswered = new WeakSet<ApiError>();

/**
 * Whether `refusal`, which ended a write, is Dispatch's verdict that it made nothing: a 4xx,
 * or a `503 BODY_TOO_SLOW` (`pageRetriesUnderKey`), it answered with no earlier attempt of the
 * write that may have landed unseen, since `writeUnderKey` makes the write again after every
 * other answer. Dispatch commits nothing of such a write, so it publishes no live event for
 * it (`EndReadHold`). An attempt may have landed unseen where the page had no answer to it in
 * this try of the write, or an answer that can come after Dispatch acted on it (a 5xx or a 408,
 * `mayHaveReachedServer`: a proxy in front of Dispatch can time a request out after it forwarded
 * it), and where an earlier try sent anything under the write's key (`carried`): a lapse stops
 * a try, and the page takes the write up in a try of its own once the person signs in again. A
 * refusal after such an attempt is no verdict: that attempt may have landed, and the retry
 * Dispatch refused says nothing of it - a snooze is a `PUT`, which sends no key, so its retry runs
 * Dispatch's handler again, which refuses a moment that has passed meanwhile - and its event may
 * still come. An earlier try counts however its attempts were answered, since this try is not
 * told, which errs only toward waiting. So may the event of a write that ended any other way -
 * stopped, interrupted by a reload, its key run out, or an error of the page's own.
 */
export function refusedByDispatch(refusal: unknown): boolean {
  return refusal instanceof ApiError && !refusedAfterUnanswered.has(refusal);
}

/** Whether `refusal`, which ended a write, is no verdict of Dispatch's: the write stopped - the
 *  reader's Stop trying, a reload long ago, its key run out - or Dispatch refused it after an
 *  attempt of it that may have landed unseen (`refusedByDispatch`). Such a write may have landed,
 *  or may land still. */
export function endedWithoutVerdict(refusal: unknown): boolean {
  return (
    refusal instanceof SendStoppedError ||
    (refusal instanceof ApiError && !refusedByDispatch(refusal))
  );
}

/** `error`, which ends a write, marked as a refusal after an attempt that may have landed unseen
 *  where `unseen` says one went out (`refusedByDispatch`). */
function endingAfter(error: unknown, unseen: boolean): unknown {
  if (unseen && error instanceof ApiError) refusedAfterUnanswered.add(error);
  return error;
}

/**
 * What a Retry of a write `refusal` ended does, in the reader's words: the one account of it a
 * surface's sentence (`stoppedWriteNote`) and the rows of the shell's indicator
 * (`notConfirmedRowNote`, `notSentRowNote`) end with. Kept changes on the sign-in page offers
 * Discard and no Retry, so its rows use `notConfirmedRowText` alone. A write that goes under its
 * key (`keyed`: a `POST` or a `PATCH`, `goesUnderKey`) is asked again under it while Dispatch
 * holds it (`sameKeyRetryNote`), and made as a new write once Dispatch has forgotten it
 * (`expiredRetryNote`), as `retriesUnderItsKey` says of `refusal`. A `PUT` or a `DELETE` sends
 * no key, and Dispatch keeps nothing under one for it, so neither promise is true of its Retry:
 * that sends the same change again, which is the same however often it is made
 * (`UNKEYED_RETRY_NOTE`).
 */
export function retryNote(keyed: boolean, refusal: Error, made: string): string {
  if (!keyed) {
    return UNKEYED_RETRY_NOTE;
  }
  return retriesUnderItsKey(refusal) ? sameKeyRetryNote(made) : expiredRetryNote(made);
}

/** What a surface's control does with a write the reader stopped (`stoppedWriteNote`): a control
 *  that makes that very press again (`retry`, `again`), with `method` the write's own, which says
 *  whether that press goes under its key (`goesUnderKey`). A plain Retry button the sentence does
 *  not name carries no label; one with its own words carries `again`, named so the sentence says
 *  which control to press. `anew` says what a control that is a press of its own sends (`mutate`,
 *  under a key of its own), and may carry `stopped` so an interrupted write that sent nothing
 *  reads as not sent (`SendInterruptedError`). */
export type StoppedControl =
  | { readonly method: WriteMethod; readonly stopped: SendStoppedError }
  | { readonly again: string; readonly method: WriteMethod; readonly stopped: SendStoppedError }
  | { readonly anew: string; readonly stopped?: SendStoppedError };

/**
 * What a surface says of its write that ended without Dispatch's verdict, in place of a failure it
 * cannot know of: where a reload interrupted the write before any request of it went out
 * (`SendInterruptedError`), it was not sent (`notSentText`), and otherwise Dispatch has not
 * confirmed `what`, which may have been `made` (`notConfirmedText`), followed by what pressing the
 * surface's control does now. A control that makes the stopped press again ends with what that
 * Retry does (`retryNote`), by the write's method. A control that is a press of its own says what
 * it sends. `SendStoppedError`'s own words are a composer's, of a message and its Retry, so a form
 * says these instead.
 */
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

/** What a row of Pending changes names of its write: what it is called, what it does once it
 *  lands (`Write.made`), and whether it goes under its key (`Write.keyed`). */
export interface RowWrite {
  readonly keyed: boolean;
  readonly label: string;
  readonly made: string;
}

/**
 * What a row of the shell's Pending changes says of a write `stopped` ended without Dispatch's
 * verdict after a request of it went out, or may have: the reader stopped it, a reload
 * interrupted it after its request went out, or its key ran out. It may have landed, so the row
 * says that Dispatch has not confirmed it and that it may have been made
 * (`notConfirmedRowText`), never that it was not saved, and ends with what its Retry does
 * (`retryNote`). Kept changes on the sign-in page offers no Retry and uses `notConfirmedRowText`
 * alone. A write a reload interrupted before any request of it went out says so instead
 * (`notSentRowNote`).
 */
export function notConfirmedRowNote(
  { keyed, label, made }: RowWrite,
  stopped: SendStoppedError
): string {
  return `${notConfirmedRowText(label, made)} ${retryNote(keyed, stopped, made)}`;
}

/** What a row of Pending changes says of a write a reload interrupted before any request of it
 *  went out (`SendInterruptedError`): it was not saved, since nothing of it reached Dispatch
 *  (`notSentRowText`), and what its Retry does (`retryNote`). */
export function notSentRowNote(
  { keyed, label, made }: RowWrite,
  interrupted: SendInterruptedError
): string {
  return `${notSentRowText(label)} ${retryNote(keyed, interrupted, made)}`;
}

/** What ended one attempt without Dispatch's verdict, and so makes the write again under its key:
 *  how long to wait first, and whether the page learning Dispatch can be reached again cuts that
 *  wait short. `undefined` for an answer that is Dispatch's verdict, or an error of the page's
 *  own, which ends the write at once. A `401` is no verdict either: the person's session lapsed,
 *  Dispatch ran nothing and keeps nothing under the key, and the write waits for them to sign in
 *  again (`Writes.signedIn`), asked again meanwhile in case the page is still signed in. Which
 *  answers of Dispatch's are no verdict is the page's rule, `pageRetriesUnderKey`: the `dispatch`
 *  command's (`retriesUnderKey`), but for a `503 BODY_TOO_SLOW`, which is a verdict, on this send:
 *  the body was still arriving at the caller's write-request bound, 45 s after the request arrived,
 *  so Dispatch cut the read and nothing of the request ran, and the same send over the same link
 *  meets the same bound - Dispatch asks for a faster link or smaller writes, which no attempt again
 *  can give. A `503 BODY_STALLED` is no
 *  verdict: the body stopped arriving, which the next attempt can get past, and the page cuts an
 *  attempt's silence (`KEYED_SEND_ATTEMPT_MS`) before Dispatch does. */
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
  if (!(error instanceof ApiError) || !pageRetriesUnderKey(error.status, error.code)) {
    return undefined;
  }
  // Dispatch said when to come back: the first request under the key is still running, it is
  // turning requests away for now (`429`), or it was too busy for this one (`503 DATABASE_BUSY`,
  // `503 REQUEST_TIMEOUT`, `busyRetryAfterMs`). Nothing the page learns elsewhere changes that,
  // and the wait is Dispatch's, not the backoff, which stays where it was. Any other `503` keeps
  // the backoff.
  if (
    (error.status === 429 && error.retryAfterMs !== undefined) ||
    busyRetryAfterMs(error) !== undefined ||
    isKeyInFlight(error)
  ) {
    return { grows: false, ms: error.retryAfterMs ?? FIRST_BACKOFF_MS, wakes: false };
  }
  return { grows: true, ms: backoff, wakes: true };
}

/**
 * Waits `ms`, and says whether it waited for a reason to try again: `false` once `signal`
 * aborts, at once. A wait that `wakes` ends early - but never before `FIRST_BACKOFF_MS` of it,
 * so a write is not asked again in a tight loop - when `regained` says the page learned Dispatch
 * can be reached again on the write's route: the browser came back online, the live socket
 * reopened after it was lost, or Dispatch answered on that route after a request there failed to
 * reach it (`reachability.ts`).
 */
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

/** How one keyed write is tried: `login` is the person who pressed it, sent on every attempt so
 *  Dispatch refuses it under anyone else's session; `carried` is the method of the request that
 *  has already gone out under this write's key, which whoever holds the page's writes knows and
 *  this loop cannot (`Writes`), and is required so that every caller says which it means:
 *  `null` is the answer that the key has carried nothing, not one reached by leaving it out.
 *  `planned` is the request the write was kept as before any attempt of it went out, which
 *  every attempt must make; `signal` stops the trying; `sent` is told each attempt's request as
 *  it goes out; `uploading` is told how much of an upload's body each attempt has sent;
 *  `failed` is told each attempt that ended without Dispatch's verdict; `unauthorized` is told
 *  each attempt Dispatch answers `401`, and answers whether the page's sign-in check, read
 *  again, still names the person who pressed it; `repeatOnce` says whether a 2xx answer asks for
 *  the same request to be sent once more under the same key (a status change whose last comment
 *  or recovery mark a bound ended), at most once, returning the repeat's answer. */
export interface KeyedWriteOptions<T = unknown> {
  readonly carried: WriteMethod | null;
  readonly failed?: () => void;
  readonly login?: string;
  readonly planned?: WriteRequest;
  readonly repeatOnce?: (answer: T) => boolean;
  readonly sent?: (request: WriteRequest) => void;
  readonly signal?: AbortSignal;
  readonly unauthorized?: () => Promise<boolean>;
  readonly uploading?: (loaded: number, total: number) => void;
}

/** A write whose attempts made more than one kind of request under one key: a page bug, since
 *  Dispatch would refuse the second as `422 KEY_REUSED`, and a queue keeping one request per write
 *  could make only one of them again after a reload. Another precondition (`ifMatch`) is another
 *  request too: an attempt that named another would save over a body the press never read. */
export class OneRequestPerWriteError extends Error {
  constructor(first: WriteRequest, next: WriteRequest) {
    super(`one write makes one request: ${requestWords(first)}, then ${requestWords(next)}`);
    this.name = "OneRequestPerWriteError";
  }
}

/** `request`'s method and path, and its precondition where it names one. */
function requestWords({ ifMatch, method, path }: WriteRequest): string {
  return ifMatch === undefined ? `${method} ${path}` : `${method} ${path} If-Match ${ifMatch}`;
}

/**
 * Makes `attempt` under `key`, the person's action's name, until Dispatch decides it. Each attempt
 * is held to `KEYED_SEND_ATTEMPT_MS` of silence, and one that ends without Dispatch's verdict -
 * the connection failed (`NetworkError`), the attempt went silent (`RequestTimeoutError`),
 * a 2xx was not JSON (`UnreadableAnswerError`), the person's session lapsed (`401`, told
 * to `unauthorized`), or Dispatch answered a 5xx but `503 BODY_TOO_SLOW` or
 * `503 CHECK_STATES_UNSETTLED`, a 408, a 429 or `409 KEY_IN_FLIGHT` (`pageRetriesUnderKey`,
 * `retryAfter`) - is made again after 1 s, 2 s,
 * 4 s … never more than 30 s apart, or after Dispatch's `Retry-After`. A `401` is a lapse only
 * while the page's sign-in check does not contradict it: a second `401` in a row, each after the
 * check said the person is still signed in, is Dispatch's verdict and refuses the write (the first
 * may be a session that rotated between the two). Only the page learning Dispatch can be reached
 * again on the write's own route - the browser coming back online, the live socket reopening after
 * it was lost, or an answer on this write's route after a request there failed at the connection
 * or went silent - starts that backoff over and ends a wait early: the write's own transport
 * failure followed by another route's answer resets nothing, nor does an answer while it was
 * reachable all along. However many attempts reach Dispatch, the key makes it act once. Resolves
 * with the 2xx, or `null` for a write that landed with no answer to give - `409 KEY_COMMITTED`,
 * or a replay that did not keep the first answer - and for a `DELETE` an earlier attempt of which
 * may have landed and which Dispatch now answers `404` (the thing is gone either way), but for a
 * `404` that names no route, which no handler gave (`isNoRoute`). Rejects
 * with anything else at once: a 4xx, a `503 BODY_TOO_SLOW` or a `503 CHECK_STATES_UNSETTLED`, its
 * refusal; an error of the page's
 * own. Every attempt must make the same request, the one the write was `planned` as if it was:
 * its method, its path and its precondition (`WriteRequest.ifMatch`), so a callback that makes
 * the attempt cannot move it (`OneRequestPerWriteError`). A write an earlier attempt of which may
 * have landed, whose next attempt finds no Dispatch process that serves its route once the
 * no-route attempts are spent - a release rolling back past it - ends not confirmed
 * (`stoppedErrorFor` its method), never refused: that earlier attempt may have reached a process
 * that does serve it. `signal` stops the trying between attempts - a wait ends at once,
 * an attempt in flight is let finish, since it may already have reached Dispatch and its answer
 * is still the write's - and the write then rejects with `SendStoppedError`. A write whose key is
 * spent (`keySpent`) ends with `SendExpiredError` before the attempt that would go under it - its
 * first, or the one after a wait - since that attempt would be a new write to Dispatch rather than
 * a repeat of the first. The key is spent by what it has carried: `carried`, the method that went
 * out under it before this call, and then the request of this call's own first attempt, told as it
 * goes out. A key that has carried nothing stops nothing, however old it is, and neither does one
 * a `PUT` or a `DELETE` went under, since those send no key at all. When `repeatOnce` returns true
 * for a 2xx answer and `signal` has not stopped the trying, the same request is tried once more
 * under the same key, as any attempt is, and the repeat's 2xx answer replaces the first; on any
 * other end of the repeat (a refusal, a stop, a spent key or an unanswered landing) the first
 * answer stands, while `OneRequestPerWriteError` still rejects.
 */
export async function writeUnderKey<T>(
  attempt: (bounds: WriteBounds) => Promise<T>,
  key: string,
  {
    carried,
    failed,
    login,
    planned,
    repeatOnce,
    sent,
    signal,
    unauthorized,
    uploading,
  }: KeyedWriteOptions<T>
): Promise<T | null> {
  let backoff = FIRST_BACKOFF_MS;
  let first: WriteRequest | undefined = planned;
  // What has gone out under this write's key: what the caller knows went out before this call,
  // and then this call's own attempts, each told as it goes out. A request told here may not
  // have reached Dispatch - the connection can fail after it leaves - which is the point: from
  // then on the key may name something there, and its age decides the write.
  let underKey: WriteMethod | null = carried;
  // Whether an attempt went out that the page has no answer to, or one that can come after
  // Dispatch acted on it (a 5xx or a 408, `mayHaveReachedServer`): a resent `DELETE` then finds the
  // thing already gone, and a refusal after it, or after an earlier try that sent under the key
  // (`carried`), says nothing of that attempt (`refusedByDispatch`).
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
  // Whether Dispatch became reachable again on this write's route - its method and path - since
  // the backoff last grew: the browser's `online`, the live socket reopening, an answer on the
  // write's own route after a request there could not reach it: the backoff starts over. Another
  // route's answer says nothing of this one - a read of the same path included - and an answer
  // while it was reachable all along (this route's 5xx) changes nothing, so a route that keeps
  // failing backs off to its cap.
  const ownRoute = (how: Reachable, route: string | undefined) =>
    how !== "answer" || (first !== undefined && route === routeOf(first.method, first.path));
  let regained = false;
  const stopListening = onReachable((how, route) => {
    if (ownRoute(how, route)) regained = true;
  });
  // Whether the last attempt was answered `401` although the sign-in check, read again, still
  // named the person: a second such answer is Dispatch's refusal, not a lapse.
  let unauthorizedWhileSignedIn = false;
  // The first 2xx answer, once `repeatOnce` asked for its request again: what the write resolves
  // with on every end of the repeat but the repeat's own 2xx and `OneRequestPerWriteError`.
  let standing: { readonly value: T } | undefined;
  try {
    for (;;) {
      // Dispatch keeps a key a day from its first request: once it has forgotten a key something
      // has already gone out under, another request under it would be a second write of the
      // person's action rather than a repeat (`keySpent`).
      if (keySpent(underKey, key, Date.now())) throw new SendExpiredError();
      try {
        const answer = await attempt({
          deadlineMs: KEYED_SEND_ATTEMPT_MS,
          key,
          login,
          progress: uploading,
          sent: told,
        });
        if (standing !== undefined || repeatOnce?.(answer) !== true || signal?.aborted === true) {
          return answer;
        }
        // The repeat starts as the write's first attempt did, under the same key.
        standing = { value: answer };
        backoff = FIRST_BACKOFF_MS;
        unauthorizedWhileSignedIn = false;
      } catch (error) {
        // No process that answered serves the route any more, once its no-route attempts were
        // spent (`isNotOfferedYet`), after an attempt that may have landed on one that did: the
        // write is not confirmed, and a Retry makes the same request.
        if (isNotOfferedYet(error) && (unanswered || carried !== null)) {
          throw stoppedErrorFor(first?.method ?? underKey);
        }
        // A `404` that names no route is not the thing gone: while a release rolls out, an older
        // build that serves no such route answered (`isNoRoute`), so nothing ran there, and the
        // unanswered attempt may have run on the other build or not at all. The client's own
        // no-route end after such an attempt is stopped above.
        const gone = error instanceof ApiError && error.status === 404 && !isNoRoute(error);
        // A write that landed with no answer to give: nothing to resolve with, or, in a repeat,
        // the first answer.
        if (
          isKeyCommitted(error) ||
          error instanceof AnswerNotKeptError ||
          (gone && unanswered && first?.method === "DELETE")
        ) {
          return standing === undefined ? null : standing.value;
        }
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
  } catch (error) {
    if (standing === undefined || error instanceof OneRequestPerWriteError) throw error;
    return standing.value;
  } finally {
    stopListening();
  }
}
