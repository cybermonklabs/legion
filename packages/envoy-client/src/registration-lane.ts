import {
  heartbeatRetryDelayMs,
  REGISTRATION_SETTLE_MS,
  unreachedRetryDelayMs,
} from "./envoy-settings";
import { UNREACHED_RETRY_TEXT } from "./inbound-outage";
import { type NativeClock, type TimerOptions, wallClock } from "./native/clock";
import { RegistrationStoppingError } from "./relay-registration";
import { EnvoyUnreachedError, mayHaveReachedListener } from "./transport";

export class RegistrationSessionChangedError extends Error {
  override readonly name = "RegistrationSessionChangedError";

  constructor(answered = false) {
    super(
      answered
        ? "the host left the session this registration was for before it was answered, so its answer counts for nothing"
        : "the host left the session this registration was for before it was sent, so it was not sent"
    );
  }
}

export interface RegistrationVisit {
  readonly session: string;
}

export interface RegistrationSend {
  readonly check: () => void;
  readonly counts: () => boolean;
  readonly fenced: () => boolean;
}

export interface OwnRegistration<Result> {
  readonly send: (sent: RegistrationSend) => Promise<Result>;
  readonly fence?: () => void;
}

export interface RegistrationLaneOptions<Result> {
  readonly session: () => string;
  readonly register: (sent: RegistrationSend) => Promise<Result>;
  readonly serialize?: <T>(send: () => Promise<T>) => Promise<T>;
  readonly schedule: (run: () => void, delayMs: number) => (() => void) | undefined;
  readonly extraTick: () => void;
  readonly clock?: NativeClock;
}

export interface RegistrationLane<Result> {
  register(own?: OwnRegistration<Result>): Promise<Result>;
  deregister<T>(session: string, remove: () => Promise<T>, settleMs?: number): Promise<T>;
  onWire(session: string): Promise<void>;
  visit(): RegistrationVisit;
  heartbeatBegan(): () => void;
  heartbeatFailed(registrationReachedNothing?: boolean): void;
  retryingText(otherwise: string): string;
  sent(): number;
  acceptedAfter(mark: number): boolean;
  stop(): void;
}

interface Waiter<Result> {
  readonly resolve: (result: Result) => void;
  readonly reject: (error: unknown) => void;
}

interface Pending<Result> extends Waiter<Result> {
  readonly own: OwnRegistration<Result>;
}

interface Sending<Result> {
  readonly seq: number;
  readonly visit: RegistrationVisit;
  readonly carried: readonly Waiter<Result>[];
  own: Pending<Result> | undefined;
  retry: boolean;
  fenced: boolean;
  started: boolean;
  wired: boolean;
  readonly ended: Promise<void>;
}

interface Owed {
  readonly kind: "short" | "extra";
  readonly delayMs: number;
  readonly drop: () => void;
}

type Outcome<Result> =
  | { readonly ok: true; readonly result: Result }
  | { readonly ok: false; readonly error: unknown };

class SkippedRegistration extends Error {}

export async function settledWithin(
  settling: Promise<unknown>,
  ms: number,
  clock: NativeClock = wallClock,
  options?: TimerOptions & { readonly signal?: AbortSignal },
): Promise<void> {
  const signal = options?.signal;
  if (signal?.aborted === true) {
    void settling.catch(() => undefined);
    return;
  }
  const waited = Promise.withResolvers<void>();
  const cancel = clock.setTimer(ms, waited.resolve, options);
  const stopWaiting = () => waited.resolve();
  signal?.addEventListener("abort", stopWaiting, { once: true });
  try {
    await Promise.race([settling.catch(() => undefined), waited.promise]);
  } finally {
    cancel();
    signal?.removeEventListener("abort", stopWaiting);
  }
}

export function registrationLane<Result>(
  options: RegistrationLaneOptions<Result>
): RegistrationLane<Result> {
  let queue: Pending<Result>[] = [];
  let riders: Waiter<Result>[] = [];
  let retryPending = false;
  let inFlight: Sending<Result> | undefined;
  const removals = new Map<string, Set<Promise<void>>>();
  let lastSent = 0;
  let stopped = false;
  let owed: Owed | undefined;
  let retries = 0;
  let visit: RegistrationVisit | undefined;
  let accepted: number | undefined;

  const drop = (): void => {
    owed?.drop();
    owed = undefined;
  };

  const endVisit = (session: string): RegistrationVisit => {
    visit = { session };
    const left = queue;
    queue = [];
    for (const pending of left) pending.reject(new RegistrationSessionChangedError());
    retryPending = false;
    if (owed?.kind === "short") drop();
    retries = 0;
    accepted = undefined;
    return visit;
  };

  const visitNow = (): RegistrationVisit => {
    const session = options.session();
    if (visit === undefined) visit = { session };
    if (visit.session === session) return visit;
    return endVisit(session);
  };

  const owe = (kind: Owed["kind"], delayMs: number, run: () => void): void => {
    drop();
    if (stopped) return;
    let live = true;
    const cancel = options.schedule(() => {
      if (!live) return;
      live = false;
      owed = undefined;
      run();
    }, delayMs);
    owed = {
      kind,
      delayMs,
      drop: () => {
        live = false;
        cancel?.();
      },
    };
  };

  const oweShort = (): void => {
    const owedIn = visitNow();
    owe("short", unreachedRetryDelayMs(retries), () => {
      if (visitNow() !== owedIn || owedIn.session === "") return;
      if (inFlight?.visit === owedIn) {
        inFlight.retry = true;
        return;
      }
      retryPending = true;
      pump();
    });
  };

  const oweExtra = (): void => owe("extra", heartbeatRetryDelayMs(), options.extraTick);

  const track = (sending: Sending<Result>, outcome: Outcome<Result>): void => {
    if (outcome.ok) {
      accepted = sending.seq;
      retries = 0;
      if (owed?.kind === "short") drop();
      return;
    }
    if (outcome.error instanceof EnvoyUnreachedError) {
      if (owed?.kind === "extra") return;
      if (sending.retry) retries += 1;
      if (owed === undefined) oweShort();
      return;
    }
    if (!sending.retry || !mayHaveReachedListener(outcome.error)) return;
    retries = 0;
    retryPending = false;
    oweExtra();
  };

  const finish = (sending: Sending<Result>, end: () => void, outcome: Outcome<Result>): void => {
    inFlight = undefined;
    if (visitNow() === sending.visit) {
      track(sending, outcome);
      for (const caller of sending.own === undefined
        ? sending.carried
        : [sending.own, ...sending.carried]) {
        if (outcome.ok) caller.resolve(outcome.result);
        else caller.reject(outcome.error);
      }
    } else {
      sending.own?.reject(
        stopped
          ? new RegistrationStoppingError()
          : new RegistrationSessionChangedError(sending.wired)
      );
      for (const rider of sending.carried) {
        if (stopped) rider.reject(new RegistrationStoppingError());
        else riders.push(rider);
      }
    }
    end();
    pump();
  };

  const send = (own: Pending<Result> | undefined, carried: Waiter<Result>[], retry: boolean) => {
    lastSent += 1;
    const { promise: ended, resolve: end } = Promise.withResolvers<void>();
    const sending: Sending<Result> = {
      seq: lastSent,
      visit: visitNow(),
      carried,
      own,
      retry,
      fenced: false,
      started: false,
      wired: false,
      ended,
    };
    inFlight = sending;
    const sent: RegistrationSend = {
      check: () => {
        if (stopped || sending.fenced) throw new RegistrationStoppingError();
        if (
          visitNow() !== sending.visit ||
          (sending.own === undefined && sending.carried.length === 0 && !sending.retry)
        ) {
          throw new SkippedRegistration();
        }
      },
      counts: () => visitNow() === sending.visit,
      fenced: () => sending.fenced,
    };
    const run = (): Promise<Result> => {
      if (stopped) throw new RegistrationStoppingError();
      sending.started = true;
      if (visitNow() !== sending.visit) throw new SkippedRegistration();
      try {
        sending.own?.own.fence?.();
      } catch (error) {
        sending.own?.reject(error);
        sending.own = undefined;
      }
      sent.check();
      sending.wired = true;
      return sending.own === undefined ? options.register(sent) : sending.own.own.send(sent);
    };
    const started =
      options.serialize === undefined
        ? new Promise<Result>((resolve) => resolve(run()))
        : options.serialize(async () => run());
    started.then(
      (result) => finish(sending, end, { ok: true, result }),
      (error: unknown) => finish(sending, end, { ok: false, error })
    );
  };

  const pump = (): void => {
    if (inFlight !== undefined || stopped) return;
    const { session } = visitNow();
    if (queue.length === 0 && riders.length === 0 && !retryPending) return;
    if (removals.has(session)) return;
    const own = queue.shift();
    const carried = riders;
    riders = [];
    const retry = retryPending;
    retryPending = false;
    send(own, carried, retry);
  };

  return {
    register(own) {
      if (stopped) return Promise.reject(new RegistrationStoppingError());
      visitNow();
      const { promise, resolve, reject } = Promise.withResolvers<Result>();
      if (own === undefined) riders.push({ resolve, reject });
      else queue.push({ own, resolve, reject });
      pump();
      return promise;
    },
    deregister(session, remove, settleMs = REGISTRATION_SETTLE_MS) {
      if (!stopped && visitNow().session === session) endVisit(session);
      const wire = inFlight?.visit.session === session ? inFlight : undefined;
      if (wire !== undefined) wire.fenced = true;
      const ended = wire?.started === true ? wire.ended : undefined;
      const removal = (async () => {
        if (ended !== undefined)
          await settledWithin(ended, settleMs, options.clock, {
            name: "deregistration settle",
            owner: "stop",
          });
        return remove();
      })();
      const done = removal.then(
        () => undefined,
        () => undefined
      );
      const pending = removals.get(session) ?? new Set<Promise<void>>();
      removals.set(session, pending.add(done));
      void done.then(() => {
        pending.delete(done);
        if (pending.size === 0) removals.delete(session);
        pump();
      });
      return removal;
    },
    onWire: (session) =>
      inFlight?.started === true && inFlight.visit.session === session
        ? inFlight.ended
        : Promise.resolve(),
    visit: visitNow,
    heartbeatBegan() {
      const debt = owed?.kind === "extra" ? owed : undefined;
      return () => {
        if (debt !== undefined && owed === debt) drop();
      };
    },
    heartbeatFailed(registrationReachedNothing = false) {
      visitNow();
      if (owed?.kind === "extra") return;
      if (registrationReachedNothing) return;
      retryPending = false;
      retries = 0;
      if (inFlight !== undefined) inFlight.retry = false;
      oweExtra();
    },
    retryingText(otherwise) {
      if (owed === undefined) return otherwise;
      return owed.kind === "short"
        ? UNREACHED_RETRY_TEXT
        : `retrying once in ${Math.round(owed.delayMs / 1000)} s, then every heartbeat`;
    },
    sent: () => lastSent,
    acceptedAfter(mark) {
      visitNow();
      return accepted !== undefined && accepted > mark;
    },
    stop() {
      if (stopped) return;
      drop();
      stopped = true;
      retryPending = false;
      const dropped = [...queue.splice(0), ...riders];
      riders = [];
      for (const waiter of dropped) waiter.reject(new RegistrationStoppingError());
    },
  };
}
