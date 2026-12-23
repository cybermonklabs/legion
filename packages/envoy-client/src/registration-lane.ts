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
  heartbeatSettled(): void;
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
  readonly session: string;
}

interface Sending<Result> {
  readonly seq: number;
  session: string;
  readonly callers: readonly Waiter<Result>[];
  retryFor: string | undefined;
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

async function settledWithin(settling: Promise<unknown>, ms: number): Promise<void> {
  const waited = Promise.withResolvers<void>();
  const timer = setTimeout(waited.resolve, ms);
  try {
    await Promise.race([settling, waited.promise]);
  } finally {
    clearTimeout(timer);
  }
}

export function registrationLane<Result>(
  options: RegistrationLaneOptions<Result>
): RegistrationLane<Result> {
  const queue: Pending<Result>[] = [];
  let riders: Waiter<Result>[] = [];
  let retryFor: string | undefined;
  let inFlight: Sending<Result> | undefined;
  const unsettled = new Set<Sending<Result>>();
  const removals = new Map<string, Promise<void>>();
  let lastSent = 0;
  let stopped = false;
  let owed: Owed | undefined;
  let retries = 0;
  let trackedSession: string | undefined;
  let accepted: { readonly seq: number; readonly session: string } | undefined;

  const drop = (): void => {
    owed?.drop();
    owed = undefined;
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
    const owedFor = trackedSession;
    owe("short", unreachedRetryDelayMs(retries), () => {
      const session = options.session();
      if (stopped || session === "" || session !== owedFor) return;
      if (inFlight !== undefined && inFlight.session === session) {
        inFlight.retryFor = session;
        return;
      }
      retryFor = session;
      pump();
    });
  };

  const oweExtra = (): void =>
    owe("extra", heartbeatRetryDelayMs(), () => {
      if (!stopped) options.extraTick();
    });

  const track = (sending: Sending<Result>, outcome: Outcome<Result>): void => {
    if (stopped) return;
    const carriedRetry = sending.retryFor === sending.session;
    if (outcome.ok) {
      accepted = { seq: sending.seq, session: sending.session };
      retries = 0;
      if (owed?.kind === "short") drop();
      return;
    }
    if (outcome.error instanceof EnvoyUnreachedError) {
      if (carriedRetry) retries += 1;
      if (owed?.kind !== "short") oweShort();
      return;
    }
    if (!carriedRetry || !mayHaveReachedListener(outcome.error)) return;
    retries = 0;
    oweExtra();
  };

  const begin = (sending: Sending<Result>): void => {
    sending.session = options.session();
    unsettled.add(sending);
    if (sending.session === trackedSession) return;
    trackedSession = sending.session;
    retries = 0;
    accepted = undefined;
    if (retryFor !== sending.session) retryFor = undefined;
    if (owed?.kind === "short") drop();
  };

  const finish = (sending: Sending<Result>, end: () => void, outcome: Outcome<Result>): void => {
    unsettled.delete(sending);
    const counted = lastSent === sending.seq && sending.session === options.session();
    inFlight = undefined;
    if (counted) track(sending, outcome);
    for (const caller of sending.callers) {
      if (outcome.ok) caller.resolve(outcome.result);
      else caller.reject(outcome.error);
    }
    end();
    pump();
  };

  const send = (
    own: Pending<Result> | undefined,
    carried: Waiter<Result>[],
    carriedRetry: string | undefined
  ) => {
    lastSent += 1;
    const { promise: ended, resolve: end } = Promise.withResolvers<void>();
    const sending: Sending<Result> = {
      seq: lastSent,
      session: options.session(),
      callers: own === undefined ? carried : [own, ...carried],
      retryFor: carriedRetry,
      ended,
    };
    inFlight = sending;
    const sent: RegistrationSend = {
      counts: () => lastSent === sending.seq && sending.session === options.session(),
    };
    const run = (): Promise<Result> => {
      begin(sending);
      return own === undefined ? options.register(sent) : own.own.send(sent);
    };
    const started =
      options.serialize === undefined
        ? new Promise<Result>((resolve) => resolve(run()))
        : options.serialize(run);
    started.then(
      (result) => finish(sending, end, { ok: true, result }),
      (error: unknown) => finish(sending, end, { ok: false, error })
    );
  };

  const pump = (): void => {
    if (inFlight !== undefined || stopped) return;
    const session = options.session();
    if (retryFor !== undefined && retryFor !== session) retryFor = undefined;
    let own: Pending<Result> | undefined;
    while (queue.length > 0) {
      const head = queue[0] as Pending<Result>;
      if (head.session !== session) {
        queue.shift();
        head.reject(new RegistrationSessionChangedError());
        continue;
      }
      try {
        head.own.fence?.();
      } catch (error) {
        queue.shift();
        head.reject(error);
        continue;
      }
      own = head;
      break;
    }
    if (own === undefined && riders.length === 0 && retryFor === undefined) return;
    const removal = removals.get(session);
    if (removal !== undefined) {
      void removal.then(pump);
      return;
    }
    if (own !== undefined) queue.shift();
    const carried = riders;
    const carriedRetry = retryFor;
    riders = [];
    retryFor = undefined;
    send(own, carried, carriedRetry);
  };

  const sendsOnWire = (session: string): Promise<void>[] =>
    [...unsettled].filter((each) => each.session === session).map((each) => each.ended);

  return {
    register(own) {
      if (stopped) return Promise.reject(new RegistrationStoppingError());
      const { promise, resolve, reject } = Promise.withResolvers<Result>();
      if (own === undefined) riders.push({ resolve, reject });
      else queue.push({ own, session: options.session(), resolve, reject });
      pump();
      return promise;
    },
    deregister(session, remove, settleMs = REGISTRATION_SETTLE_MS) {
      for (const pending of queue.filter((each) => each.session === session)) {
        queue.splice(queue.indexOf(pending), 1);
        pending.reject(new RegistrationSessionChangedError());
      }
      if (accepted?.session === session) accepted = undefined;
      const ended = sendsOnWire(session);
      const removal = (async () => {
        if (ended.length > 0) await settledWithin(Promise.all(ended), settleMs);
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
    onWire: (session) => Promise.all(sendsOnWire(session)).then(() => undefined),
    heartbeatFailed() {
      if (stopped || owed !== undefined) return;
      oweExtra();
    },
    heartbeatSettled() {
      if (owed?.kind === "extra") drop();
    },
    retryingText(otherwise) {
      if (owed === undefined) return otherwise;
      return owed.kind === "short"
        ? UNREACHED_RETRY_TEXT
        : `retrying once in ${Math.round(owed.delayMs / 1000)} s, then every heartbeat`;
    },
    sent: () => lastSent,
    acceptedAfter: (mark) =>
      accepted !== undefined && accepted.seq > mark && accepted.session === options.session(),
    stop() {
      if (stopped) return;
      drop();
      stopped = true;
      retryFor = undefined;
      const dropped = [...queue.splice(0), ...riders];
      riders = [];
      for (const waiter of dropped) waiter.reject(new RegistrationStoppingError());
    },
  };
}
