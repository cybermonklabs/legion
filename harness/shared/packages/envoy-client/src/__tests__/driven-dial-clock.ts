import { until } from "@legion/test-fixtures/wait";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import {
  connectNats,
  type NatsDialClock,
  type NatsDialHooks,
  type NatsDialPlan,
} from "../nats-connection";

export interface HeldTimer {
  readonly kind: "wait" | "bound";
  readonly ms: number;
  readonly armedAt: number;
}

export interface DrivenDialClock {
  readonly clock: NatsDialClock;
  held(): readonly HeldTimer[];
  advance(ms: number): void;
  end(timer: HeldTimer): void;
}

export function drivenDialClock(write: (step: string) => void): DrivenDialClock {
  let reading = 0;
  const held = new Map<HeldTimer, () => void>();
  const hold = (kind: HeldTimer["kind"], ms: number, run: () => void): HeldTimer => {
    const timer = { kind, ms, armedAt: reading };
    held.set(timer, run);
    write(`${kind} ${ms} armed`);
    return timer;
  };
  return {
    clock: {
      now: () => reading,
      sleep: (ms) => {
        const { promise, resolve } = Promise.withResolvers<void>();
        hold("wait", ms, resolve);
        return promise;
      },
      arm: (ms, expire) => {
        const timer = hold("bound", ms, expire);
        return () => {
          if (held.delete(timer)) write(`bound ${ms} disarmed`);
        };
      },
    },
    held: () => [...held.keys()],
    advance: (ms) => {
      reading += ms;
      write(`clock moved ${ms} ms on`);
    },
    end: (timer) => {
      const run = held.get(timer);
      if (run === undefined) throw new Error(`the ${timer.kind} of ${timer.ms} ms is not held`);
      held.delete(timer);
      reading = Math.max(reading, timer.armedAt + timer.ms);
      write(`${timer.kind} ${timer.ms} ended`);
      run();
    },
  };
}

export type Outcome<T> =
  | { readonly value: T; readonly error?: undefined }
  | {
      readonly value?: undefined;
      readonly error: {
        readonly name?: unknown;
        readonly code?: unknown;
        readonly message: string;
      };
    };

export async function outcomeOf<T>(promise: Promise<T>): Promise<Outcome<T>> {
  try {
    return { value: await promise };
  } catch (error) {
    return { error: error as { name?: unknown; code?: unknown; message: string } };
  }
}

/** What a dial the server closed with no `-ERR` fails with: the client writes its CONNECT into
 *  the closing socket, so the socket's own error (EPIPE or ECONNRESET) is usually what the close
 *  carries, and nats.js's own `ConnectionError` saying the connection closed where it carries
 *  none (`closedWith`). */
export const CLOSED_DIAL_REASONS: readonly string[] = [
  "ConnectionError: connection closed",
  "EPIPE",
  "ECONNRESET",
];

/** What a failed dial's close carried: the socket's code, else nats.js's error by its name and
 *  text. */
export function closedWith(error: Outcome<unknown>["error"]): string {
  return typeof error?.code === "string" ? error.code : `${error?.name}: ${error?.message}`;
}

export interface DrivenDial {
  readonly steps: readonly string[];
  readonly driven: DrivenDialClock;
  readonly dials: readonly {
    readonly options: ConnectionOptions;
    readonly connecting: Promise<NatsConnection>;
  }[];
  readonly outcome: Promise<Outcome<NatsConnection>>;
  ended(): Outcome<NatsConnection> | undefined;
}

export function dialOnDrivenClock(
  connect: (options: ConnectionOptions) => Promise<NatsConnection>,
  options: ConnectionOptions,
  plan: NatsDialPlan,
  hooks: Omit<NatsDialHooks, "clock"> = {}
): DrivenDial {
  const steps: string[] = [];
  const driven = drivenDialClock((step) => steps.push(step));
  const dials: { options: ConnectionOptions; connecting: Promise<NatsConnection> }[] = [];
  let ended: Outcome<NatsConnection> | undefined;
  const outcome = outcomeOf(
    connectNats(
      (dialOptions) => {
        const connecting = connect(dialOptions);
        dials.push({ options: dialOptions, connecting });
        steps.push(`dial ${dials.length}`);
        return connecting;
      },
      options,
      plan,
      { ...hooks, clock: driven.clock }
    )
  );
  void outcome.then((settled) => {
    ended = settled;
  });
  return { steps, driven, dials, outcome, ended: () => ended };
}

export async function heldBound(
  run: DrivenDial,
  ready: () => boolean = () => true
): Promise<HeldTimer> {
  const next = await until("the dial's bound", () => {
    const ended = run.ended();
    if (ended !== undefined) return ended;
    if (!ready()) return false;
    return run.driven.held().find((timer) => timer.kind === "bound") ?? "none";
  });
  if (next === "none") throw new Error("the dial is under way and holds no bound");
  if ("kind" in next) return next;
  throw new Error(`the dial ended before it armed a bound: ${Bun.inspect(next)}`);
}
