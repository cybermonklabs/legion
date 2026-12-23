import {
  heartbeatRetryDelayMs,
  UNREACHED_RETRY_MAX_MS,
  unreachedRetryDelayMs,
} from "./envoy-settings";
import { EnvoyUnreachedError } from "./transport";

export interface OwedRetry {
  readonly kind: "unreached" | "extra";
  readonly delayMs: number;
}

export interface RegistrationOutcome {
  superseded(): boolean;
  refused(error: unknown): void;
  accepted(): void;
}

export interface RegistrationRetry {
  sending(session: string): RegistrationOutcome;
  heartbeatFailed(atRegistration: boolean): void;
  owed(): OwedRetry | undefined;
  retryingText(otherwise: string): string;
  stop(): void;
}

export interface RegistrationRetryOptions {
  readonly run: (stillOwed: () => boolean) => PromiseLike<unknown> | undefined;
  readonly schedule: (run: () => void, delayMs: number) => (() => void) | undefined;
}

interface Owed extends OwedRetry {
  readonly after: number;
  readonly madeGoodByRegistration: boolean;
  readonly chain: object;
}

export function registrationRetry({ run, schedule }: RegistrationRetryOptions): RegistrationRetry {
  let owed: Owed | undefined;
  let timer: object | undefined;
  let dropTimer: (() => void) | undefined;
  let session: string | undefined;
  let sent = 0;
  let acceptedUpTo = 0;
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
