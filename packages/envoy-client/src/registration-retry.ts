// packages/envoy-client/src/registration-retry.ts
//
// The retry a session owes after a registration failed, whichever path sent it. Every host's
// registration reports here as it is sent and as it ends (`registerWithRelay`,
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

/**
 * How one registration ended, told to the tracker that `sending` answered it from, so the
 * outcome counts for that registration and the session it covers alone.
 */
export interface RegistrationOutcome {
  /**
   * Whether a registration sent since has made this one's outcome moot: one of another session,
   * which the host has moved to, or a later one of this session that was accepted. Neither its
   * acceptance nor its failure is then news of the session the host registers.
   */
  superseded(): boolean;
  /**
   * It failed with `error`. One that reached no listener (`EnvoyUnreachedError`) owes the short
   * retry, in place of an extra call owed, unless a short retry is owed already. One that may
   * have reached the listener (a timeout, a 5xx) puts the extra call in place of a short retry
   * owed or spent by it, and otherwise owes nothing: the heartbeat decides (`heartbeatFailed`).
   */
  refused(error: unknown): void;
  /**
   * It was accepted: what a failure of a registration sent no later than it owes is dropped, and
   * the short retries start over. An extra call owed for a step of the heartbeat after its own
   * accepted registration stays owed: no registration redoes that step.
   */
  accepted(): void;
}

/** One host's retry tracker (`registrationRetry`). */
export interface RegistrationRetry {
  /**
   * A registration of `session` (its own agent subject) is being sent, from whichever path: it
   * carries what a short retry owed would, so that retry is spent; an extra call owed is spent
   * only by its own registration. A registration of another session than the last one sent is
   * the host's move to it, which drops what was owed. Answers how this registration ends.
   */
  sending(session: string): RegistrationOutcome;
  /**
   * A heartbeat tick from the interval failed: it owes its one extra call, unless a retry is owed
   * already. `atRegistration` is whether it failed at its own registration, which a registration
   * accepted from any path then makes good; one that failed at another step only its own retry
   * makes good.
   */
  heartbeatFailed(atRegistration: boolean): void;
  /** The retry owed now. */
  owed(): OwedRetry | undefined;
  /** When the session registers again, for the line that reports a failure: the retry owed, worded
   *  once for every host, or `otherwise` when none is. */
  retryingText(otherwise: string): string;
  /** The session's stop: what is owed is dropped, and nothing is owed after it. */
  stop(): void;
}

/** What `registrationRetry` takes. */
export interface RegistrationRetryOptions {
  /**
   * Runs the retry, the host's heartbeat tick as a retry, and answers the work it started, which
   * settles once that tick has ended; nothing where it started none. The tick reads `stillOwed`
   * just before it sends its registration, and sends none once it answers false: a registration
   * another path sent while a short retry's tick waited took that retry's place. An extra call's
   * tick, once its timer has run, is made whatever was sent meanwhile, since it redoes every step
   * of the heartbeat and not only its registration.
   */
  readonly run: (stillOwed: () => boolean) => PromiseLike<unknown> | undefined;
  /**
   * Runs `run` once `delayMs` has passed, and answers how to drop it, where the host's timer can
   * be dropped. One that cannot runs nothing once dropped or replaced.
   */
  readonly schedule: (run: () => void, delayMs: number) => (() => void) | undefined;
}

/** A retry owed, with what its own registration and an acceptance are measured against. */
interface Owed extends OwedRetry {
  /** The registrations sent before this one was owed: only an acceptance of a later one drops
   *  it. */
  readonly after: number;
  /** For an extra call: whether a registration accepted from another path makes good what it is
   *  for. */
  readonly madeGoodByRegistration: boolean;
  /** The same while a retry comes again unsent, so a tick of it reads it as still owed. */
  readonly chain: object;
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
 * One retry is owed at a time, and each outcome counts for its own registration and session
 * (`RegistrationOutcome`): a registration of a session the host has left, or one older than a
 * registration accepted since, changes nothing. A short retry is spent by a registration sent
 * from whichever path, and the extra call only by its own; a retry whose tick ends having sent
 * none, because the host's own registration work was still under way or the tick failed before it
 * registered, stays owed and comes again on the same wait.
 */
export function registrationRetry({ run, schedule }: RegistrationRetryOptions): RegistrationRetry {
  let owed: Owed | undefined;
  // The timer of the retry owed. One a newer retry replaced, or a drop dropped, finds another
  // here and runs nothing, as a host's timer that cannot be dropped still fires.
  let timer: object | undefined;
  let dropTimer: (() => void) | undefined;
  // The session of the last registration sent, how many were sent, and the latest of them
  // accepted, so an outcome is weighed against what was sent after it.
  let session: string | undefined;
  let sent = 0;
  let acceptedUpTo = 0;
  // The short retries whose own registration was sent since the last accepted registration:
  // where the next one's wait starts.
  let retries = 0;
  let stopped = false;

  const drop = (): void => {
    dropTimer?.();
    dropTimer = undefined;
    timer = undefined;
    owed = undefined;
  };
  const owe = (
    kind: OwedRetry["kind"],
    after: number,
    madeGoodByRegistration: boolean,
    chain: object = {}
  ): void => {
    drop();
    if (stopped) return;
    const retry: Owed = {
      kind,
      delayMs: kind === "unreached" ? unreachedRetryDelayMs(retries) : heartbeatRetryDelayMs(),
      after,
      madeGoodByRegistration,
      chain,
    };
    owed = retry;
    const armed = {};
    timer = armed;
    dropTimer = schedule(() => {
      if (timer !== armed) return;
      // Due: still owed, with no timer, until a registration is sent or the tick ends.
      timer = undefined;
      dropTimer = undefined;
      const comeAgain = (): void => {
        if (owed === retry && timer === undefined) {
          owe(kind, after, madeGoodByRegistration, chain);
        }
      };
      const started = run(() => kind === "extra" || owed?.chain === chain);
      if (started === undefined) comeAgain();
      else started.then(comeAgain, comeAgain);
    }, retry.delayMs);
  };

  return {
    sending(registered) {
      if (registered !== session) {
        session = registered;
        acceptedUpTo = sent;
        retries = 0;
        drop();
      }
      sent += 1;
      const seq = sent;
      let spent: OwedRetry["kind"] | undefined;
      if (owed !== undefined && !(owed.kind === "extra" && timer !== undefined)) {
        // A short retry whose timer already ran is the one this registration makes.
        if (owed.kind === "unreached" && timer === undefined) retries += 1;
        spent = owed.kind;
        drop();
      }
      const superseded = (): boolean => registered !== session || seq < acceptedUpTo;
      return {
        superseded,
        refused(error) {
          if (stopped || superseded()) return;
          if (error instanceof EnvoyUnreachedError) {
            if (owed?.kind !== "unreached") owe("unreached", seq, true);
          } else if (spent === "unreached" || owed?.kind === "unreached") {
            owe("extra", seq, true);
          }
        },
        accepted() {
          if (registered !== session) return;
          acceptedUpTo = Math.max(acceptedUpTo, seq);
          if (owed !== undefined) {
            if (seq < owed.after) return;
            if (owed.kind === "unreached" || owed.madeGoodByRegistration) drop();
          }
          retries = 0;
        },
      };
    },
    heartbeatFailed(atRegistration) {
      if (stopped || owed !== undefined) return;
      owe("extra", sent, atRegistration);
    },
    owed: () => (owed === undefined ? undefined : { kind: owed.kind, delayMs: owed.delayMs }),
    retryingText(otherwise) {
      if (owed === undefined) return otherwise;
      return owed.kind === "unreached"
        ? `retrying within ${UNREACHED_RETRY_MAX_MS / 1000} s until a registration is accepted`
        : `retrying once in ${Math.round(owed.delayMs / 1000)} s, then every heartbeat`;
    },
    stop() {
      stopped = true;
      drop();
    },
  };
}
