import { LISTENER_CALL_TIMEOUT_MS, SESSION_HEARTBEAT_MS } from "@legion/contracts";
import {
  CATCHUP_RESPONSE_THRESHOLD_DEFAULT_MS,
  CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
} from "@legion/contracts/envoy-native";
import { NATS_RECONNECT_WAIT_MS } from "../nats-connection";

/**
 * The one clock and the periods of the native session library. Every time the library reads and
 * every wait it arms goes through a `NativeClock` its caller hands it, `systemClock` unless a test
 * hands it one it drives, so no test of the library waits on a real period. No other module of
 * `src/native/` reads `Date.now`, `performance.now`, `setTimeout` or `setInterval`.
 */

/** The clock the library reads and arms its waits on. */
export interface NativeClock {
  /** Milliseconds since the Unix epoch, on a clock that never moves back while the process runs. */
  now(): number;
  /** Calls `fire` once, `ms` milliseconds from now, unless the returned cancel runs first. A cancel
   *  after the call, or a second cancel, does nothing. */
  setTimer(ms: number, fire: () => void): () => void;
}

/** The longest wait `setTimer` arms: setTimeout keeps a delay in a signed 32-bit count and fires a
 *  longer one at once, so a longer wait is refused rather than cut short. */
export const NATIVE_TIMER_MAX_MS = 2 ** 31 - 1;

/** Refuses a wait that is not a whole number of milliseconds from 0 to NATIVE_TIMER_MAX_MS. */
export function checkTimerMs(ms: number): void {
  if (!Number.isSafeInteger(ms) || ms < 0 || ms > NATIVE_TIMER_MAX_MS) {
    throw new RangeError(`${ms} ms is no wait from 0 to ${NATIVE_TIMER_MAX_MS} ms`);
  }
}

/** Resolves after `ms` of `clock`, a wait past NATIVE_TIMER_MAX_MS cut to it: a wait an answer
 *  names (a retry refusal's `retry_after_ms`) may run to JSON_SEQUENCE_MAX, past any timer, and
 *  the longest timer serves rather than a refusal. */
export function after(clock: NativeClock, ms: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  clock.setTimer(Math.min(ms, NATIVE_TIMER_MAX_MS), resolve);
  return promise;
}

/** The process's own clock: `performance.now()` from the process's start time, so it reads the
 *  epoch and never moves back when the wall clock is set back. */
export const systemClock: NativeClock = {
  now: () => performance.timeOrigin + performance.now(),
  setTimer: (ms, fire) => {
    checkTimerMs(ms);
    const timer = setTimeout(fire, ms);
    return () => clearTimeout(timer);
  },
};

declare const periodsBrand: unique symbol;

/** The library's periods, in milliseconds. Only `nativePeriods` makes one, so each holds a
 *  checked value. */
export interface NativePeriods {
  /** Between two heartbeats, each a tail check of the context and a presence write. */
  readonly heartbeatMs: number;
  /** Between two presence writes. */
  readonly presenceMs: number;
  /** How long the library waits for a catch-up answer before it counts the answer lost: R. */
  readonly catchupAnswerWaitMs: number;
  /** The wait before the next attempt after an `unavailable` that names no interval of its own. */
  readonly unavailableRetryMs: number;
  /** Between two dials of a lost connection. */
  readonly reconnectMs: number;
  /** How long a request other than catch-up waits for its answer before its result is unknown. */
  readonly requestTimeoutMs: number;
  /** How long a sender reservation or its settle waits for the catch-up service's answer before
   *  the send counts it unanswered: a reservation unanswered by then answers the send's caller
   *  `unavailable` and publishes nothing. */
  readonly reservationWaitMs: number;
  /** The wait before the library asks its host again about a copy or gap it answered `wait`. */
  readonly hostRetryMs: number;
  /** How long the library waits for its host's answer to a challenge's report or to
   *  `contextIsNew` before it counts the call unanswered and asks again. */
  readonly hostAnswerWaitMs: number;
  /** The least time between two watermark moves of one context. */
  readonly watermarkMinIntervalMs: number;
  readonly [periodsBrand]: true;
}

export type NativePeriodName = Exclude<keyof NativePeriods, typeof periodsBrand>;

/** One hour: the watermark moves at most once an hour for each context. */
export const WATERMARK_MIN_INTERVAL_MS = 60 * 60 * 1000;

/** Each period's default, and why. */
export const NATIVE_PERIOD_DEFAULTS: Readonly<Record<NativePeriodName, number>> = {
  // A session's live window holds three heartbeats and one whole call (THIRD_REFRESH_DONE_MS), so
  // two heartbeats may fail and the third still keeps the session live.
  heartbeatMs: SESSION_HEARTBEAT_MS,
  // A reader judges a presence by its stored time against the same live window, so presence keeps
  // the heartbeat's interval.
  presenceMs: SESSION_HEARTBEAT_MS,
  // The session export's response threshold R: an answer can still arrive until then.
  catchupAnswerWaitMs: CATCHUP_RESPONSE_THRESHOLD_DEFAULT_MS,
  // The interval the catch-up endpoint itself answers `unavailable` with.
  unavailableRetryMs: CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  // The wait between redials that a session plugin's seed or credential-less connection takes
  // (natsConnectionOptions' reconnectTimeWait in ../nats-connection.ts).
  reconnectMs: NATS_RECONNECT_WAIT_MS,
  // The bound one envoy-client call to the listener waits for its answer.
  requestTimeoutMs: LISTENER_CALL_TIMEOUT_MS,
  // A send through the listener, whose sender-limit take the reservation replaces, waits that same
  // bound for its whole answer, so a native send waits no longer for its reservation.
  reservationWaitMs: LISTENER_CALL_TIMEOUT_MS,
  // A host answers `wait` while its authority is away; asking again at the interval catch-up
  // gives its own `unavailable` neither floods the authority nor holds mail long once it is back.
  hostRetryMs: CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  // A challenge holds the context unregistered until its host answers; the presence keeps the
  // session live meanwhile, so a host silent for a heartbeat is asked again within that window.
  hostAnswerWaitMs: SESSION_HEARTBEAT_MS,
  // The watermark rule: at most one move an hour for each context.
  watermarkMinIntervalMs: WATERMARK_MIN_INTERVAL_MS,
};

const PERIOD_NAMES = Object.keys(NATIVE_PERIOD_DEFAULTS) as NativePeriodName[];

/**
 * The periods, each from `overrides` or its default (NATIVE_PERIOD_DEFAULTS). Throws a RangeError
 * for a period that is no whole number of milliseconds from 1 to NATIVE_TIMER_MAX_MS, for a
 * watermark interval under an hour, which would move the watermark more often than the rule
 * allows, and for a name that is no period, so a misspelt override is never left out unseen.
 */
export function nativePeriods(
  overrides: Partial<Record<NativePeriodName, number>> = {}
): NativePeriods {
  for (const name of Object.keys(overrides)) {
    if (!(PERIOD_NAMES as string[]).includes(name)) {
      throw new RangeError(`${name} is no period of the native library`);
    }
  }
  const periods: Record<string, number> = {};
  for (const name of PERIOD_NAMES) {
    const ms = overrides[name] ?? NATIVE_PERIOD_DEFAULTS[name];
    if (!Number.isSafeInteger(ms) || ms < 1 || ms > NATIVE_TIMER_MAX_MS) {
      throw new RangeError(`${name} ${ms} is no period from 1 to ${NATIVE_TIMER_MAX_MS} ms`);
    }
    periods[name] = ms;
  }
  if ((periods.watermarkMinIntervalMs as number) < WATERMARK_MIN_INTERVAL_MS) {
    throw new RangeError(
      `watermarkMinIntervalMs ${periods.watermarkMinIntervalMs} is under one hour, the watermark's least interval`
    );
  }
  return Object.freeze(periods) as unknown as NativePeriods;
}
