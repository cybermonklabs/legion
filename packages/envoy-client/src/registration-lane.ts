import {
  heartbeatRetryDelayMs,
  REGISTRATION_SETTLE_MS,
  unreachedRetryDelayMs,
} from "./envoy-settings";
import { UNREACHED_RETRY_TEXT } from "./inbound-outage";
import { RegistrationStoppingError } from "./relay-registration";
import { EnvoyUnreachedError, mayHaveReachedListener } from "./transport";

export class RegistrationSessionChangedError extends Error {
  override readonly name = "RegistrationSessionChangedError";

  constructor() {
    super(
      "the host left the session this registration was for before it was sent, so it was not sent"
    );
  }
}

export interface RegistrationSend {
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
}

export interface RegistrationLane<Result> {
  register(own?: OwnRegistration<Result>): Promise<Result>;
  deregister<T>(session: string, remove: () => Promise<T>, settleMs?: number): Promise<T>;
  onWire(session: string): Promise<void>;
  heartbeatFailed(): void;
  heartbeatSettled(mark: number): void;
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
  epoch: number;
  session: string;
  callers: readonly Waiter<Result>[];
  retry: boolean;
  fenced: boolean;
  started: boolean;
  readonly ended: Promise<void>;
}

interface Owed {
  readonly kind: "short" | "extra";
  readonly delayMs: number;
  readonly atSeq: number;
  readonly drop: () => void;
}

type Outcome<Result> =
  | { readonly ok: true; readonly result: Result }
  | { readonly ok: false; readonly error: unknown };

class SkippedRegistration extends Error {}

export async function settledWithin(settling: Promise<unknown>, ms: number): Promise<void> {
  const waited = Promise.withResolvers<void>();
  const timer = setTimeout(waited.resolve, ms);
  try {
    await Promise.race([settling.catch(() => undefined), waited.promise]);
  } finally {
    clearTimeout(timer);
  }
}

export function registrationLane<Result>(
  options: RegistrationLaneOptions<Result>
): RegistrationLane<Result> {
  let queue: Pending<Result>[] = [];
  let riders: Waiter<Result>[] = [];
  let retryPending = false;
  let inFlight: Sending<Result> | undefined;
  const removals = new Map<string, Promise<void>>();
  let lastSent = 0;
  let stopped = false;
  let owed: Owed | undefined;
  let retries = 0;
  let current: string | undefined;
  let epoch = 0;
  let accepted: number | undefined;

  const drop = (): void => {
    owed?.drop();
    owed = undefined;
  };

  const sessionNow = (): string => {
    const session = options.session();
    if (session === current) return session;
    const first = current === undefined;
    current = session;
    epoch += 1;
    if (first) return session;
    const left = queue;
    queue = [];
    for (const pending of left) pending.reject(new RegistrationSessionChangedError());
    retryPending = false;
    if (owed?.kind === "short") drop();
    retries = 0;
    accepted = undefined;
    return session;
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
      atSeq: lastSent,
      drop: () => {
        live = false;
        cancel?.();
      },
    };
  };

  const oweShort = (): void => {
    const owedIn = epoch;
    owe("short", unreachedRetryDelayMs(retries), () => {
      if (sessionNow() === "" || epoch !== owedIn) return;
      if (inFlight?.epoch === epoch) {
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
    sessionNow();
    if (sending.epoch === epoch) track(sending, outcome);
    for (const caller of sending.callers) {
      if (outcome.ok) caller.resolve(outcome.result);
      else caller.reject(outcome.error);
    }
    end();
    pump();
  };

  const send = (own: Pending<Result> | undefined, carried: Waiter<Result>[], retry: boolean) => {
    lastSent += 1;
    const { promise: ended, resolve: end } = Promise.withResolvers<void>();
    const sending: Sending<Result> = {
      seq: lastSent,
      epoch,
      session: current ?? "",
      callers: own === undefined ? carried : [own, ...carried],
      retry,
      fenced: false,
      started: false,
      ended,
    };
    inFlight = sending;
    const sent: RegistrationSend = {
      counts: () => {
        sessionNow();
        return sending.epoch === epoch;
      },
      fenced: () => sending.fenced,
    };
    const dropOwn = (error: unknown): void => {
      own?.reject(error);
      own = undefined;
      sending.callers = carried;
    };
    const run = (): Promise<Result> => {
      if (stopped) throw new RegistrationStoppingError();
      sending.started = true;
      const session = sessionNow();
      if (sending.epoch !== epoch) {
        dropOwn(new RegistrationSessionChangedError());
        if (carried.length === 0) throw new SkippedRegistration();
        sending.epoch = epoch;
        sending.session = session;
        sending.retry = false;
        sending.fenced = false;
      }
      if (sending.fenced) throw new RegistrationStoppingError();
      try {
        own?.own.fence?.();
      } catch (error) {
        dropOwn(error);
        if (carried.length === 0 && !sending.retry) throw new SkippedRegistration();
      }
      return own === undefined ? options.register(sent) : own.own.send(sent);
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
    const session = sessionNow();
    if (queue.length === 0 && riders.length === 0 && !retryPending) return;
    const removal = removals.get(session);
    if (removal !== undefined) {
      void removal.then(pump);
      return;
    }
    const own = queue.shift();
    const carried = riders;
    riders = [];
    const retry = retryPending;
    retryPending = false;
    send(own, carried, retry);
  };

  const onWire = (session: string): Promise<void> =>
    inFlight?.started === true && inFlight.session === session ? inFlight.ended : Promise.resolve();

  return {
    register(own) {
      if (stopped) return Promise.reject(new RegistrationStoppingError());
      sessionNow();
      const { promise, resolve, reject } = Promise.withResolvers<Result>();
      if (own === undefined) riders.push({ resolve, reject });
      else queue.push({ own, resolve, reject });
      pump();
      return promise;
    },
    deregister(session, remove, settleMs = REGISTRATION_SETTLE_MS) {
      sessionNow();
      const wire = inFlight?.session === session ? inFlight : undefined;
      if (wire !== undefined) wire.fenced = true;
      const ended = wire?.started === true ? wire.ended : undefined;
      const removal = (async () => {
        if (ended !== undefined) await settledWithin(ended, settleMs);
        return remove();
      })();
      const done = removal.then(
        () => undefined,
        () => undefined
      );
      removals.set(session, done);
      void done.then(() => {
        if (removals.get(session) === done) removals.delete(session);
        pump();
      });
      return removal;
    },
    onWire,
    heartbeatFailed() {
      sessionNow();
      if (owed === undefined) oweExtra();
    },
    heartbeatSettled(mark) {
      if (owed?.kind === "extra" && owed.atSeq <= mark) drop();
    },
    retryingText(otherwise) {
      if (owed === undefined) return otherwise;
      return owed.kind === "short"
        ? UNREACHED_RETRY_TEXT
        : `retrying once in ${Math.round(owed.delayMs / 1000)} s, then every heartbeat`;
    },
    sent: () => lastSent,
    acceptedAfter(mark) {
      sessionNow();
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
