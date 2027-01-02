import { heartbeatRetryDelayMs } from "./envoy-settings";

export class RegistrationStoppingError extends Error {
  override readonly name = "RegistrationStoppingError";

  constructor() {
    super("this session is stopping, so it registers nothing");
  }
}

export class RegistrationSessionChangedError extends Error {
  override readonly name = "RegistrationSessionChangedError";

  constructor(answered = false) {
    super(
      answered
        ? "the host left the session this registration was for before it was answered, so it counts for nothing, whether or not it was sent"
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
}

export interface OwnRegistration<Result> {
  readonly send: (sent: RegistrationSend) => Promise<Result>;
  readonly fence?: () => void;
}

export interface RegistrationLaneOptions<Result> {
  readonly session: () => string;
  readonly register: (sent: RegistrationSend) => Promise<Result>;
  readonly schedule: (run: () => void, delayMs: number) => (() => void) | undefined;
  readonly extraTick: () => void;
}

export interface RegistrationLane<Result> {
  register(own?: OwnRegistration<Result>): Promise<Result>;
  onWire(session: string): Promise<void>;
  visit(): RegistrationVisit;
  heartbeatBegan(): () => void;
  heartbeatFailed(): void;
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
  started: boolean;
  wired: boolean;
  readonly ended: Promise<void>;
}

interface Owed {
  readonly delayMs: number;
  readonly drop: () => void;
}

type Outcome<Result> =
  | { readonly ok: true; readonly result: Result }
  | { readonly ok: false; readonly error: unknown };

class SkippedRegistration extends Error {}

export function registrationLane<Result>(
  options: RegistrationLaneOptions<Result>
): RegistrationLane<Result> {
  let queue: Pending<Result>[] = [];
  let riders: Waiter<Result>[] = [];
  let inFlight: Sending<Result> | undefined;
  let lastSent = 0;
  let stopped = false;
  let owed: Owed | undefined;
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
    accepted = undefined;
    return visit;
  };

  const visitNow = (): RegistrationVisit => {
    const session = options.session();
    if (visit === undefined) visit = { session };
    if (visit.session === session) return visit;
    return endVisit(session);
  };

  const oweExtra = (): void => {
    drop();
    if (stopped) return;
    let live = true;
    const delayMs = heartbeatRetryDelayMs();
    const cancel = options.schedule(() => {
      if (!live) return;
      live = false;
      owed = undefined;
      options.extraTick();
    }, delayMs);
    owed = {
      delayMs,
      drop: () => {
        live = false;
        cancel?.();
      },
    };
  };

  const finish = (sending: Sending<Result>, end: () => void, outcome: Outcome<Result>): void => {
    inFlight = undefined;
    if (visitNow() === sending.visit) {
      if (outcome.ok) accepted = sending.seq;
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

  const send = (own: Pending<Result> | undefined, carried: Waiter<Result>[]) => {
    lastSent += 1;
    const { promise: ended, resolve: end } = Promise.withResolvers<void>();
    const sending: Sending<Result> = {
      seq: lastSent,
      visit: visitNow(),
      carried,
      own,
      started: false,
      wired: false,
      ended,
    };
    inFlight = sending;
    const sent: RegistrationSend = {
      check: () => {
        if (stopped) throw new RegistrationStoppingError();
        if (
          visitNow() !== sending.visit ||
          (sending.own === undefined && sending.carried.length === 0)
        ) {
          throw new SkippedRegistration();
        }
      },
      counts: () => visitNow() === sending.visit,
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
    new Promise<Result>((resolve) => resolve(run())).then(
      (result) => finish(sending, end, { ok: true, result }),
      (error: unknown) => finish(sending, end, { ok: false, error })
    );
  };

  const pump = (): void => {
    if (inFlight !== undefined || stopped) return;
    visitNow();
    if (queue.length === 0 && riders.length === 0) return;
    const own = queue.shift();
    const carried = riders;
    riders = [];
    send(own, carried);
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
    onWire: (session) =>
      inFlight?.started === true && inFlight.visit.session === session
        ? inFlight.ended
        : Promise.resolve(),
    visit: visitNow,
    heartbeatBegan() {
      const debt = owed;
      return () => {
        if (debt !== undefined && owed === debt) drop();
      };
    },
    heartbeatFailed() {
      visitNow();
      if (owed === undefined) oweExtra();
    },
    retryingText(otherwise) {
      return owed === undefined
        ? otherwise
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
      const dropped = [...queue.splice(0), ...riders];
      riders = [];
      for (const waiter of dropped) waiter.reject(new RegistrationStoppingError());
    },
  };
}
