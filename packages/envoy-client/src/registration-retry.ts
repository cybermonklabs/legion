// packages/envoy-client/src/registration-retry.ts
//
// The retry a session owes after a registration failed, whichever path sent it. Every host's
// registration reports here as it reports to the outage report (`registerWithRelay`,
// `./relay-registration`), so the policy is one, and a path added later is covered too: the host
// supplies only what a retry runs (its heartbeat's retry tick) and the timer.

import {
  heartbeatRetryDelayMs,
  UNREACHED_RETRY_MAX_MS,
  unreachedRetryDelayMs,
} from "./envoy-settings";
import { EnvoyUnreachedError } from "./transport";

/**
 * The retry a session owes: the short one of a registration that reached no listener
 * (`unreached`, `unreachedRetryDelayMs`), or the one extra call of a failure that may have
 * reached it (`extra`, `heartbeatRetryDelayMs`), and the wait its timer was set for.
 */
export interface OwedRetry {
  readonly kind: "unreached" | "extra";
  readonly delayMs: number;
}

/** When a session that owes `owed` registers again, worded once for every host's line that
 *  reports a failed registration. */
export function owedRetryText(owed: OwedRetry): string {
  return owed.kind === "unreached"
    ? `retrying within ${UNREACHED_RETRY_MAX_MS / 1000} s until a registration is accepted`
    : `retrying once in ${Math.round(owed.delayMs / 1000)} s, then every heartbeat`;
}

/** One session's retry tracker (`registrationRetry`). */
export interface RegistrationRetry {
  /**
   * A registration is being sent, from whichever path: it carries what the retry owed would, so
   * that retry is spent, and the registration's own outcome decides what is owed next.
   */
  sending(): void;
  /**
   * A registration failed with `error`. One that reached no listener (`EnvoyUnreachedError`)
   * owes the short retry, unless one is owed already. One that may have reached the listener (a
   * timeout, a 5xx) puts the extra call in place of a short retry owed or spent by it, and
   * otherwise owes nothing: the heartbeat decides (`heartbeatFailed`).
   */
  refused(error: unknown): void;
  /** A registration was accepted: whatever is owed is dropped, and the short retries start over. */
  accepted(): void;
  /** A heartbeat tick from the interval failed: it owes its one extra call, unless a retry is
   *  owed already. */
  heartbeatFailed(): void;
  /** The retry owed now, for the line that reports a failure. */
  owed(): OwedRetry | undefined;
  /** The session's stop: what is owed is dropped, and nothing is owed after it. */
  stop(): void;
}

/** What `registrationRetry` takes. */
export interface RegistrationRetryOptions {
  /**
   * Runs the retry, the host's heartbeat tick as a retry, and answers the work it started, which
   * settles once that tick has ended; nothing where it started none.
   */
  readonly run: () => PromiseLike<unknown> | undefined;
  /**
   * Runs `run` once `delayMs` has passed, and answers how to drop it, where the host's timer can
   * be dropped. One that cannot runs nothing once dropped or replaced.
   */
  readonly schedule: (run: () => void, delayMs: number) => (() => void) | undefined;
}

/**
 * The retry a session owes after a registration failed. A registration that reached no listener
 * cost it nothing, so it is retried after half to all of 1 s, and each retry that is refused so
 * waits up to twice as long, to 15 s (`unreachedRetryDelayMs`), until a registration is accepted:
 * a session whose resolver failed is registered within 15 s of it answering again. A failure that
 * may have reached the listener may have met one under load, so it keeps the heartbeat's one
 * extra call, 20 to 40 s later (`heartbeatRetryDelayMs`), and that call takes the place of a short
 * retry, which would meet the listener again within seconds.
 *
 * One retry is owed at a time, and only a registration sent spends it, from whichever path: a
 * retry whose tick ends having sent none, because the host's own registration work was still
 * under way or the tick failed before it registered, stays owed and comes again on the same
 * wait. An accepted registration drops it.
 */
export function registrationRetry({ run, schedule }: RegistrationRetryOptions): RegistrationRetry {
  let owed: OwedRetry | undefined;
  // The timer of the retry owed. One a newer retry replaced, or a drop dropped, finds another
  // here and runs nothing, as a host's timer that cannot be dropped still fires.
  let timer: object | undefined;
  let dropTimer: (() => void) | undefined;
  // The kind of retry the registration under way spent (`sending`), until its outcome.
  let spent: OwedRetry["kind"] | undefined;
  // The short retries whose own registration was sent since the last accepted registration:
  // where the next one's wait starts.
  let retries = 0;
  let stopped = false;

  const next = (kind: OwedRetry["kind"]): OwedRetry => ({
    kind,
    delayMs: kind === "unreached" ? unreachedRetryDelayMs(retries) : heartbeatRetryDelayMs(),
  });
  const drop = (): void => {
    dropTimer?.();
    dropTimer = undefined;
    timer = undefined;
    owed = undefined;
  };
  const owe = (retry: OwedRetry): void => {
    drop();
    if (stopped) return;
    owed = retry;
    const armed = {};
    timer = armed;
    dropTimer = schedule(() => {
      if (timer !== armed) return;
      // Due: still owed, with no timer, until a registration is sent or the tick ends.
      timer = undefined;
      dropTimer = undefined;
      const comeAgain = (): void => {
        if (owed === retry && timer === undefined) owe(next(retry.kind));
      };
      const started = run();
      if (started === undefined) comeAgain();
      else started.then(comeAgain, comeAgain);
    }, retry.delayMs);
  };

  return {
    sending() {
      if (owed === undefined) return;
      // A short retry whose timer already ran is the one this registration makes.
      if (owed.kind === "unreached" && timer === undefined) retries += 1;
      spent = owed.kind;
      drop();
    },
    refused(error) {
      const spentKind = spent;
      spent = undefined;
      if (stopped) return;
      if (error instanceof EnvoyUnreachedError) {
        if (owed?.kind !== "unreached") owe(next("unreached"));
      } else if (spentKind === "unreached" || owed?.kind === "unreached") {
        owe(next("extra"));
      }
    },
    accepted() {
      spent = undefined;
      retries = 0;
      drop();
    },
    heartbeatFailed() {
      if (stopped || owed !== undefined) return;
      owe(next("extra"));
    },
    owed: () => owed,
    stop() {
      stopped = true;
      spent = undefined;
      drop();
    },
  };
}
