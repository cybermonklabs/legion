import { afterAll, mock } from "bun:test";
import { AsyncLocalStorage } from "node:async_hooks";
import * as NodeFs from "node:fs";
import * as NodeFsPromises from "node:fs/promises";
import { resolve } from "node:path";
import * as NodeTimersPromises from "node:timers/promises";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import type { Arrival, CaughtHold, HoldPoint, ListenerModel } from "./listener-model";

export type ChoiceKind = "call" | "frame" | "write" | "timer" | "event" | "advance" | "kill";

export interface Choice {
  readonly id: string;
  readonly kind: ChoiceKind;
  readonly process: string | undefined;
  readonly what: string;
}

export interface Schedule {
  readonly seed: number;
  readonly taken: readonly string[];
}

export interface Taken<T = unknown> {
  readonly outcome: T;
}

export interface Send {
  readonly process: string;
  readonly method: string;
  readonly path: string;
  readonly body: string | undefined;
}

export type ProcessFetch = (
  input: Parameters<typeof fetch>[0],
  init?: Parameters<typeof fetch>[1]
) => Promise<Response>;

export interface ProcessTimer {
  readonly clear: () => void;
}

export interface ScheduledProcess {
  readonly name: string;
  readonly now: () => number;
  readonly offset: () => number;
  readonly alive: () => boolean;
  readonly random: () => number;
  readonly run: <T>(body: () => T) => T;
  readonly track: <T>(work: Promise<T>) => Promise<T>;
  readonly timer: (
    callback: () => void,
    delayMs: number,
    options: { readonly source: string; readonly repeat?: boolean }
  ) => ProcessTimer;
  readonly frame: (lane: string, what: string, deliver: () => void) => void;
  readonly onKill: (freeze: () => void) => void;
}

export interface SchedulerOptions {
  readonly seed: number;
  readonly listener?: ListenerModel;
}

export interface Scheduler {
  readonly now: () => number;
  readonly start: (name: string, options?: { readonly offset?: number }) => ScheduledProcess;
  readonly fetchFor: (process: ScheduledProcess, others?: ProcessFetch) => ProcessFetch;
  readonly hold: (match: (arrival: Arrival) => boolean, where: HoldPoint) => void;
  readonly event: (id: string, perform: () => unknown, enabled?: () => boolean) => void;
  readonly inject: <T>(id: string, perform: () => T) => Promise<Taken<T>>;
  readonly choices: () => readonly Choice[];
  readonly take: (id: string) => Promise<Taken>;
  readonly settle: () => Promise<void>;
  readonly settled: <T>(what: string, pending: PromiseLike<T>) => Promise<T>;
  readonly drive: <T>(
    what: string,
    pending: PromiseLike<T>,
    accept: (choice: Choice) => boolean
  ) => Promise<T>;
  /**
   * Releases each held call, newest first, and takes each frame, write and timer that is due until
   * `ms` of virtual time have passed. False says that a limit of steps ended it before that.
   */
  readonly drain: (ms: number) => Promise<boolean>;
  readonly advance: (ms: number) => Promise<Taken>;
  readonly lag: (process: ScheduledProcess, offset: number) => Promise<Taken>;
  readonly kill: (process: ScheduledProcess) => void;
  readonly schedule: () => Schedule;
  readonly sends: () => readonly Send[];
  readonly uninstall: () => void;
}

export const VIRTUAL_EPOCH = Date.UTC(2026, 0, 1);

const VIRTUAL_MONOTONIC_START = 1_000_000;

const BUILT_IN = ["call", "frame", "write", "timer", "advance", "lag", "kill"];

const TIMED_OUT = "The operation timed out.";

const MOST_DRAIN_STEPS = 10_000;

type Outcome<T> = { readonly value: T } | { readonly error: unknown };

type Enabled = Choice & { readonly perform: () => unknown };

type VirtualTimer = {
  readonly seq: number;
  readonly owner: ProcessState;
  readonly source: string;
  readonly delay: number;
  readonly repeat: boolean;
  readonly fire: () => void;
  due: number;
  cleared: boolean;
};

type Parked = {
  readonly seq: number;
  readonly owner: ProcessState;
  readonly id: string;
  readonly kind: "frame" | "write";
  readonly lane: string;
  readonly what: string;
  readonly open: () => void;
};

type FileOperation = {
  readonly owner: ProcessState;
  readonly settle: (outcome: Outcome<unknown>) => void;
  outcome: Outcome<unknown> | undefined;
};

type ProcessState = ScheduledProcess & {
  readonly index: number;
  readonly busy: () => number;
  readonly io: <T>(what: string, begin: () => Promise<T>) => Promise<T>;
  readonly gate: (what: string) => Promise<void>;
  readonly immediate: (callback: () => void) => NodeJS.Immediate;
  readonly arm: (
    callback: () => void,
    delayMs: number,
    source: string,
    repeat: boolean
  ) => VirtualTimer;
  readonly freeze: () => void;
  offsetMs: number;
  running: number;
};

class VirtualTimeout {
  constructor(readonly timer: VirtualTimer) {}

  ref(): this {
    return this;
  }

  unref(): this {
    return this;
  }

  hasRef(): boolean {
    return !this.timer.cleared;
  }

  [Symbol.toPrimitive](): number {
    return this.timer.seq;
  }
}

const processContext = new AsyncLocalStorage<ProcessState>();

let installed: string | undefined;

export function currentProcess(): ScheduledProcess | undefined {
  return processContext.getStore();
}

function never<T>(): Promise<T> {
  return Promise.withResolvers<T>().promise;
}

export function seededDraw(seed: number, name: string): () => number {
  let state = 2_166_136_261;
  for (const character of `${seed}:${name}`) {
    state = Math.imul(state ^ character.charCodeAt(0), 16_777_619);
  }
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), 1 | state);
    mixed = (mixed + Math.imul(mixed ^ (mixed >>> 7), 61 | mixed)) ^ mixed;
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4_294_967_296;
  };
}

function fillRandom<T extends ArrayBufferView | null>(draw: () => number, view: T): T {
  if (view === null) return view;
  const bytes = new Uint8Array(view.buffer, view.byteOffset, view.byteLength);
  for (let index = 0; index < bytes.length; index += 1) bytes[index] = Math.floor(draw() * 256);
  return view;
}

function uuidFrom(draw: () => number): `${string}-${string}-${string}-${string}-${string}` {
  const bytes = fillRandom(draw, new Uint8Array(16));
  bytes[6] = ((bytes[6] ?? 0) & 0x0f) | 0x40;
  bytes[8] = ((bytes[8] ?? 0) & 0x3f) | 0x80;
  const hex = Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

function wholeMilliseconds(ms: number, what: string): number {
  if (!Number.isSafeInteger(ms) || ms < 0) {
    throw new RangeError(`${what} by whole milliseconds, not ${ms}`);
  }
  return ms;
}

function watched<T>(pending: PromiseLike<T>): () => Outcome<T> | undefined {
  let outcome: Outcome<T> | undefined;
  Promise.resolve(pending).then(
    (value) => {
      outcome = { value };
    },
    (error: unknown) => {
      outcome = { error };
    }
  );
  return () => outcome;
}

function unwrap<T>(outcome: Outcome<T>): T {
  if ("error" in outcome) throw outcome.error;
  return outcome.value;
}

export function createScheduler(options: SchedulerOptions): Scheduler {
  if (installed !== undefined) {
    throw new Error("a scheduler is already installed: uninstall it before creating another");
  }
  const { seed, listener } = options;
  const saved = {
    setTimeout: globalThis.setTimeout,
    setInterval: globalThis.setInterval,
    clearTimeout: globalThis.clearTimeout,
    clearInterval: globalThis.clearInterval,
    setImmediate: globalThis.setImmediate,
    clearImmediate: globalThis.clearImmediate,
    abortTimeout: Object.getOwnPropertyDescriptor(AbortSignal, "timeout"),
    date: globalThis.Date,
    dateNow: Object.getOwnPropertyDescriptor(Date, "now"),
    performanceNow: Object.getOwnPropertyDescriptor(performance, "now"),
    random: Object.getOwnPropertyDescriptor(Math, "random"),
    randomUUID: Object.getOwnPropertyDescriptor(crypto, "randomUUID"),
    getRandomValues: Object.getOwnPropertyDescriptor(crypto, "getRandomValues"),
  };
  const real = {
    abortTimeout: AbortSignal.timeout.bind(AbortSignal),
    dateNow: Date.now.bind(Date),
    performanceNow: performance.now.bind(performance),
    random: Math.random.bind(Math),
    randomUUID: crypto.randomUUID.bind(crypto),
    getRandomValues: crypto.getRandomValues.bind(crypto),
  };
  installed = "installed";

  let elapsed = 0;
  let epoch = 0;
  let quietEpoch = -1;
  let lastActor = "the test";
  let parkedSeq = 0;
  const processes = new Map<string, ProcessState>();
  const timers = new Set<VirtualTimer>();
  const parked: Parked[] = [];
  const operations: FileOperation[] = [];
  const caught: { readonly hold: CaughtHold; readonly at: number }[] = [];
  const events = new Map<
    string,
    { readonly perform: () => unknown; readonly enabled: () => boolean }
  >();
  const taken: string[] = [];
  const sent: Send[] = [];

  const touch = (actor: string): void => {
    epoch += 1;
    lastActor = actor;
  };

  const realTurn = (): Promise<void> => {
    const turned = Promise.withResolvers<void>();
    saved.setImmediate(turned.resolve);
    return turned.promise;
  };

  const heldCalls = (name: string): number =>
    listener === undefined
      ? 0
      : listener
          .log()
          .filter(
            (arrival) =>
              arrival.process === name &&
              arrival.held !== undefined &&
              arrival.holdEnd === undefined &&
              arrival.end === undefined
          ).length;

  const live = (): ProcessState[] => [...processes.values()].filter((each) => each.alive());

  const start: Scheduler["start"] = (name, { offset = 0 } = {}) => {
    if (processes.has(name)) throw new Error(`the scheduler already has a process named ${name}`);
    let alive = true;
    const counts = { timer: 0, frame: 0, write: 0 };
    const draw = seededDraw(seed, name);
    const freezes: (() => void)[] = [];
    const park = (kind: "frame" | "write", lane: string, what: string, open: () => void) => {
      counts[kind] += 1;
      parkedSeq += 1;
      parked.push({
        seq: parkedSeq,
        owner: process,
        id: `${kind}:${name}:${counts[kind]}`,
        kind,
        lane,
        what,
        open,
      });
      touch(name);
    };
    const process: ProcessState = {
      name,
      index: processes.size,
      offsetMs: offset,
      running: 0,
      now: () => VIRTUAL_EPOCH + elapsed + process.offsetMs,
      offset: () => process.offsetMs,
      alive: () => alive,
      random: draw,
      run: (body) => {
        if (!alive) throw new Error(`${name} was killed, so nothing of it runs`);
        touch(name);
        return processContext.run(process, body);
      },
      track: (work) => {
        process.running += 1;
        touch(name);
        const done = () => {
          process.running -= 1;
          touch(name);
        };
        return work.then(
          (value) => {
            done();
            return value;
          },
          (error: unknown) => {
            done();
            throw error;
          }
        );
      },
      arm: (callback, delayMs, source, repeat) => {
        const delay = Number.isFinite(delayMs) && delayMs >= 1 ? delayMs : 1;
        counts.timer += 1;
        const timer: VirtualTimer = {
          seq: counts.timer,
          owner: process,
          source,
          delay,
          repeat,
          fire: callback,
          due: elapsed + delay,
          cleared: !alive,
        };
        if (alive) {
          timers.add(timer);
          touch(name);
        }
        return timer;
      },
      timer: (callback, delayMs, { source, repeat = false }) => {
        const timer = process.arm(callback, delayMs, source, repeat);
        return {
          clear: () => {
            timer.cleared = true;
            timers.delete(timer);
          },
        };
      },
      frame: (lane, what, deliver) => {
        if (alive) park("frame", lane, what, deliver);
      },
      gate: (what) => {
        const opened = Promise.withResolvers<void>();
        if (alive) park("write", what, what, opened.resolve);
        return opened.promise;
      },
      io: <T>(what: string, begin: () => Promise<T>): Promise<T> => {
        const settled = Promise.withResolvers<T>();
        const operation: FileOperation = {
          owner: process,
          outcome: undefined,
          settle: (outcome) => {
            if ("error" in outcome) settled.reject(outcome.error);
            else settled.resolve(outcome.value as T);
          },
        };
        operations.push(operation);
        touch(name);
        begin().then(
          (value) => {
            operation.outcome = { value };
          },
          (error: unknown) => {
            operation.outcome = {
              error: error instanceof Error ? error : new Error(`${what} failed: ${String(error)}`),
            };
          }
        );
        return settled.promise;
      },
      immediate: (callback) => {
        process.running += 1;
        touch(name);
        return saved.setImmediate(() => {
          process.running -= 1;
          touch(name);
          if (alive) processContext.run(process, callback);
        });
      },
      busy: () =>
        Math.max(0, process.running - heldCalls(name)) +
        operations.filter((operation) => operation.owner === process).length,
      onKill: (freeze) => {
        freezes.push(freeze);
      },
      freeze: () => {
        if (!alive) return;
        alive = false;
        listener?.kill(name);
        for (const timer of [...timers]) if (timer.owner === process) timers.delete(timer);
        for (let index = parked.length - 1; index >= 0; index -= 1) {
          if (parked[index]?.owner === process) parked.splice(index, 1);
        }
        for (let index = operations.length - 1; index >= 0; index -= 1) {
          if (operations[index]?.owner === process) operations.splice(index, 1);
        }
        for (const freeze of freezes) freeze();
      },
    };
    processes.set(name, process);
    return process;
  };

  const own = (process: ScheduledProcess): ProcessState => {
    const state = processes.get(process.name);
    if (state === undefined || state.alive !== process.alive) {
      throw new Error(`${process.name} is not a process of this scheduler`);
    }
    return state;
  };

  const timerChoices = (): Enabled[] => {
    const firsts: VirtualTimer[] = [];
    for (const process of live()) {
      const first = [...timers]
        .filter((timer) => timer.owner === process)
        .sort((one, other) => one.due - other.due || one.seq - other.seq)[0];
      if (first !== undefined && first.due <= elapsed) firsts.push(first);
    }
    return firsts
      .sort((one, other) => one.due - other.due || one.owner.index - other.owner.index)
      .map((timer) => ({
        id: `timer:${timer.owner.name}:${timer.seq}`,
        kind: "timer",
        process: timer.owner.name,
        what: `${timer.source} due at ${timer.due}`,
        perform: () => {
          if (timer.repeat) timer.due += timer.delay;
          else timers.delete(timer);
          timer.owner.run(timer.fire);
        },
      }));
  };

  const parkedChoices = (kind: "frame" | "write"): Enabled[] =>
    parked
      .filter((each) => each.kind === kind && each.owner.alive())
      .filter(
        (each) =>
          kind === "write" ||
          parked.find((other) => other.owner === each.owner && other.lane === each.lane) === each
      )
      .map((each) => ({
        id: each.id,
        kind,
        process: each.owner.name,
        what: each.what,
        perform: () => {
          parked.splice(parked.indexOf(each), 1);
          touch(each.owner.name);
          each.open();
        },
      }));

  const callChoices = (): Enabled[] =>
    caught
      .filter(({ hold }) => hold.open())
      .sort((one, other) => one.hold.arrival.index - other.hold.arrival.index)
      .flatMap(({ hold, at }) => {
        const { process, index, op, held } = hold.arrival;
        const choice = (end: string, perform: () => void): Enabled => ({
          id: `call:${process}:${index}:${end}`,
          kind: "call",
          process,
          what: `${end} the ${op} held ${held}`,
          perform: () => {
            touch(process);
            perform();
          },
        });
        return [
          ...(elapsed - at <= hold.appliedWithinMs ? [choice("release", hold.release)] : []),
          ...(hold.waits()
            ? [choice("fail", () => hold.fail(503)), choice("drop", hold.drop)]
            : []),
        ];
      });

  const enabled = (): Enabled[] => {
    const armed = [...timers].filter((timer) => timer.owner.alive() && timer.due > elapsed);
    const next =
      armed.length === 0 ? undefined : Math.min(...armed.map((timer) => timer.due)) - elapsed;
    return [
      ...callChoices(),
      ...parkedChoices("frame"),
      ...parkedChoices("write"),
      ...timerChoices(),
      ...[...events]
        .filter(([, event]) => event.enabled())
        .map(
          ([id, event]): Enabled => ({
            id,
            kind: "event",
            process: undefined,
            what: id,
            perform: event.perform,
          })
        ),
      ...(next === undefined
        ? []
        : [
            {
              id: `advance:${Math.ceil(next)}`,
              kind: "advance" as const,
              process: undefined,
              what: `move virtual time to the next timer, ${Math.ceil(next)} ms on`,
              perform: () => advanceBy(Math.ceil(next)),
            },
          ]),
      ...live().map(
        (process): Enabled => ({
          id: `kill:${process.name}`,
          kind: "kill",
          process: process.name,
          what: `crash ${process.name}`,
          perform: () => process.freeze(),
        })
      ),
    ];
  };

  const describe = (): string =>
    [
      ...live().map(
        (process) =>
          `${process.name}: ${process.running} tracked, ${heldCalls(process.name)} held, ${
            operations.filter((operation) => operation.owner === process).length
          } file operations undelivered`
      ),
      `enabled: ${
        enabled()
          .map(({ id }) => id)
          .join(", ") || "nothing"
      }`,
    ].join("; ");

  const deliverNextFileOperation = (): void => {
    const head = operations[0];
    if (head?.outcome === undefined) return;
    operations.shift();
    touch(head.owner.name);
    head.settle(head.outcome);
  };

  const quiescent = (): boolean =>
    operations.length === 0 && live().every((process) => process.busy() === 0);

  const settle = async (): Promise<void> => {
    if (processContext.getStore() !== undefined) {
      throw new Error("settle runs outside every simulated process");
    }
    await realTurn();
    if (!quiescent()) {
      await turnsUntil("the simulated processes to reach quiescence", quiescent, {
        each: deliverNextFileOperation,
        turn: realTurn,
        state: describe,
      });
    }
    quietEpoch = epoch;
  };

  const advanceBy = (ms: number): void => {
    elapsed += ms;
    touch("the clock");
  };

  const builtIn = (id: string): (() => unknown) | undefined => {
    const [kind, first, second] = id.split(":");
    if (kind === "advance" && first !== undefined && second === undefined) {
      const ms = wholeMilliseconds(Number(first), "virtual time moves forward");
      return () => advanceBy(ms);
    }
    if (kind === "lag" && first !== undefined && second !== undefined) {
      const process = processes.get(first);
      const offset = Number(second);
      if (process === undefined || !Number.isSafeInteger(offset)) return undefined;
      return () => {
        process.offsetMs = offset;
        touch(process.name);
      };
    }
    return undefined;
  };

  const take = async (id: string): Promise<Taken> => {
    await settle();
    const perform = builtIn(id) ?? enabled().find((choice) => choice.id === id)?.perform;
    if (perform === undefined) {
      throw new Error(
        `${id} is not an enabled action; enabled: ${
          enabled()
            .map((choice) => choice.id)
            .join(", ") || "nothing"
        }`
      );
    }
    taken.push(id);
    const outcome = perform();
    if (outcome instanceof Promise) outcome.catch(() => undefined);
    await settle();
    return { outcome };
  };

  const event: Scheduler["event"] = (id, perform, isEnabled = () => true) => {
    if (BUILT_IN.includes(id.split(":")[0] ?? "")) {
      throw new Error(
        `an event id may not begin with a built-in kind (${BUILT_IN.join(", ")}): ${id}`
      );
    }
    if (events.has(id)) throw new Error(`the scheduler already has an event ${id}`);
    events.set(id, { perform, enabled: isEnabled });
  };

  const installTime = (): void => {
    const current = (): ProcessState | undefined => {
      const process = processContext.getStore();
      return process !== undefined && processes.get(process.name) === process ? process : undefined;
    };
    const arm = (
      repeat: boolean,
      callback: (...args: unknown[]) => void,
      delay: number | undefined,
      args: unknown[]
    ): Timer => {
      const process = current();
      if (process === undefined) {
        return (repeat ? saved.setInterval : saved.setTimeout)(callback, delay, ...args);
      }
      const source = repeat ? "setInterval" : "setTimeout";
      const timer = process.arm(() => callback(...args), delay ?? 0, source, repeat);
      return new VirtualTimeout(timer) as unknown as Timer;
    };
    const clear = (fallback: (handle?: Timer) => void) => (handle?: Timer) => {
      if (handle instanceof VirtualTimeout) {
        handle.timer.cleared = true;
        timers.delete(handle.timer);
        return;
      }
      fallback(handle);
    };
    globalThis.setTimeout = ((
      callback: (...args: unknown[]) => void,
      delay?: number,
      ...args: unknown[]
    ) => arm(false, callback, delay, args)) as typeof setTimeout;
    globalThis.setInterval = ((
      callback: (...args: unknown[]) => void,
      delay?: number,
      ...args: unknown[]
    ) => arm(true, callback, delay, args)) as typeof setInterval;
    globalThis.clearTimeout = clear(saved.clearTimeout) as typeof clearTimeout;
    globalThis.clearInterval = clear(saved.clearInterval) as typeof clearInterval;
    const immediates = new Map<unknown, ProcessState>();
    globalThis.setImmediate = ((callback: (...args: unknown[]) => void, ...args: unknown[]) => {
      const process = current();
      if (process === undefined) return saved.setImmediate(callback, ...args);
      const handle: NodeJS.Immediate = process.immediate(() => {
        immediates.delete(handle);
        callback(...args);
      });
      immediates.set(handle, process);
      return handle;
    }) as typeof setImmediate;
    globalThis.clearImmediate = ((handle?: NodeJS.Immediate) => {
      const process = immediates.get(handle);
      if (process !== undefined) {
        immediates.delete(handle);
        process.running -= 1;
        touch(process.name);
      }
      saved.clearImmediate(handle);
    }) as typeof clearImmediate;
    AbortSignal.timeout = (ms: number): AbortSignal => {
      const process = current();
      if (process === undefined) return real.abortTimeout(ms);
      const controller = new AbortController();
      process.timer(() => controller.abort(new DOMException(TIMED_OUT, "TimeoutError")), ms, {
        source: "AbortSignal.timeout",
      });
      return controller.signal;
    };
    const virtualNow = (): number => VIRTUAL_EPOCH + elapsed + (current()?.offsetMs ?? 0);
    Date.now = virtualNow;
    globalThis.Date = new Proxy(saved.date, {
      construct: (target, args, newTarget) =>
        Reflect.construct(target, args.length === 0 ? [virtualNow()] : args, newTarget),
      apply: (target) => new target(virtualNow()).toString(),
    });
    performance.now = () =>
      current() === undefined ? real.performanceNow() : VIRTUAL_MONOTONIC_START + elapsed;
    Math.random = () => current()?.random() ?? real.random();
    crypto.randomUUID = () => {
      const process = current();
      return process === undefined ? real.randomUUID() : uuidFrom(process.random);
    };
    crypto.getRandomValues = (<T extends ArrayBufferView | null>(view: T): T => {
      const process = current();
      return process === undefined ? real.getRandomValues(view) : fillRandom(process.random, view);
    }) as typeof crypto.getRandomValues;
  };

  const uninstall = (): void => {
    if (installed === undefined) return;
    for (const process of processes.values()) process.freeze();
    globalThis.setTimeout = saved.setTimeout;
    globalThis.setInterval = saved.setInterval;
    globalThis.clearTimeout = saved.clearTimeout;
    globalThis.clearInterval = saved.clearInterval;
    globalThis.setImmediate = saved.setImmediate;
    globalThis.clearImmediate = saved.clearImmediate;
    globalThis.Date = saved.date;
    const restore = (target: object, key: string, descriptor: PropertyDescriptor | undefined) => {
      if (descriptor === undefined) Reflect.deleteProperty(target, key);
      else Object.defineProperty(target, key, descriptor);
    };
    restore(AbortSignal, "timeout", saved.abortTimeout);
    restore(saved.date, "now", saved.dateNow);
    restore(performance, "now", saved.performanceNow);
    restore(Math, "random", saved.random);
    restore(crypto, "randomUUID", saved.randomUUID);
    restore(crypto, "getRandomValues", saved.getRandomValues);
    installed = undefined;
  };

  installTime();

  const scheduler: Scheduler = {
    now: () => VIRTUAL_EPOCH + elapsed,
    start,
    fetchFor: (
      process,
      others = async () => Response.json({ error: "not found" }, { status: 404 })
    ) => {
      const state = own(process);
      const interests = listener?.fetchFor(process.name);
      return async (input, init) => {
        if (!state.alive()) return never<Response>();
        const url = new URL(input instanceof Request ? input.url : String(input));
        sent.push({
          process: process.name,
          method: init?.method ?? (input instanceof Request ? input.method : "GET"),
          path: url.pathname,
          body: typeof init?.body === "string" ? init.body : undefined,
        });
        const response = await state.track(
          interests !== undefined &&
            (url.pathname.startsWith("/v1/interests/") || url.pathname.startsWith("/v1/roles/"))
            ? interests(input, init)
            : others(input, init)
        );
        return state.alive() ? response : never<Response>();
      };
    },
    hold: (match, where) => {
      if (listener === undefined)
        throw new Error("the scheduler holds calls only of its listener model");
      listener.holdEvery(match, where, (hold) => {
        caught.push({ hold, at: elapsed });
        touch(hold.arrival.process);
      });
    },
    event,
    inject: async <T>(id: string, perform: () => T): Promise<Taken<T>> => {
      if (!events.has(id)) {
        let used = false;
        event(
          id,
          () => {
            used = true;
            return perform();
          },
          () => !used
        );
      }
      const { outcome } = await take(id);
      return { outcome: outcome as T };
    },
    choices: () => enabled().map(({ id, kind, process, what }) => ({ id, kind, process, what })),
    take,
    settle,
    settled: async (what, pending) => {
      const outcome = watched(pending);
      await settle();
      const seen = outcome();
      if (seen === undefined)
        throw new Error(`${what} is still pending at quiescence (${describe()})`);
      return unwrap(seen);
    },
    drive: async (what, pending, accept) => {
      const outcome = watched(pending);
      for (;;) {
        await settle();
        const seen = outcome();
        if (seen !== undefined) return unwrap(seen);
        const next = scheduler.choices().find(accept);
        if (next === undefined) {
          throw new Error(`${what} is still pending at quiescence (${describe()})`);
        }
        await take(next.id);
      }
    },
    drain: async (ms) => {
      const end = elapsed + wholeMilliseconds(ms, "a drain lasts");
      for (let step = 0; step < MOST_DRAIN_STEPS; step += 1) {
        const choices = scheduler.choices();
        const next =
          choices.filter(({ kind, id }) => kind === "call" && id.endsWith(":release")).at(-1) ??
          choices.find(({ kind }) => kind === "frame" || kind === "write" || kind === "timer") ??
          choices.find(({ kind }) => kind === "advance" && elapsed < end);
        if (next === undefined) return true;
        if (next.kind !== "advance") await take(next.id);
        else await scheduler.advance(Math.min(Number(next.id.split(":")[1]), end - elapsed));
      }
      return false;
    },
    advance: (ms) => take(`advance:${wholeMilliseconds(ms, "virtual time moves forward")}`),
    lag: (process, offset) => {
      if (!Number.isSafeInteger(offset)) {
        throw new RangeError(`a clock lags by whole milliseconds, not ${offset}`);
      }
      return take(`lag:${own(process).name}:${offset}`);
    },
    kill: (process) => {
      const state = own(process);
      if (epoch !== quietEpoch || !quiescent()) {
        throw new Error(
          `the scheduler refuses to kill ${process.name}: it is not quiescent, since ${lastActor} ran after the last settle`
        );
      }
      taken.push(`kill:${process.name}`);
      state.freeze();
      touch(process.name);
    },
    schedule: () => ({ seed, taken: [...taken] }),
    sends: () => sent.map((send) => ({ ...send })),
    uninstall,
  };
  return scheduler;
}

function throughProcess(process: ProcessState, opened: unknown): unknown {
  if (typeof opened !== "object" || opened === null || !("fd" in opened)) return opened;
  return new Proxy(opened, {
    get: (target, key) => {
      const member: unknown = Reflect.get(target, key, target);
      if (typeof member !== "function") return member;
      return (...args: unknown[]) => {
        const result: unknown = member.apply(target, args);
        return result instanceof Promise ? process.io(String(key), () => result) : result;
      };
    },
  });
}

export function scheduledFileSystem<Module extends object>(
  native: Module,
  gate?: (name: string, args: readonly unknown[]) => string | undefined
): Module {
  const wrapped: Record<string, unknown> = {};
  for (const [name, value] of Object.entries(native)) {
    if (typeof value !== "function" || name === "watch") {
      wrapped[name] = name === "default" ? wrapped : value;
      continue;
    }
    wrapped[name] = (...args: unknown[]) => {
      const process = processContext.getStore();
      if (process === undefined || installed === undefined) return value(...args);
      const parkedAs = gate?.(name, args);
      const begin = () =>
        process.io(name, async () => throughProcess(process, await value(...args)));
      return parkedAs === undefined ? begin() : process.gate(parkedAs).then(begin);
    };
  }
  return wrapped as Module;
}

type FilePoll = {
  readonly owner: ProcessState;
  readonly file: string;
  readonly listeners: Set<NodeFs.StatsListener>;
  previous: NodeFs.Stats;
  timer: ProcessTimer | undefined;
};

const NODE_WATCH_FILE_INTERVAL_MS = 5_007;

const POLLED_STAT_FIELDS = [
  "dev",
  "ino",
  "mode",
  "uid",
  "gid",
  "size",
  "mtimeMs",
  "ctimeMs",
  "birthtimeMs",
] as const;

export function scheduledFileWatch<
  Module extends Pick<typeof NodeFs, "Stats" | "statSync" | "watchFile" | "unwatchFile">,
>(native: Module): Module {
  const polls = new Set<FilePoll>();
  const statOf = (file: string): NodeFs.Stats => {
    const found = native.statSync(file, { throwIfNoEntry: false });
    if (found !== undefined) return found;
    const epoch = new Date(0);
    const zeroed = {
      ...Object.fromEntries(
        [...POLLED_STAT_FIELDS, "nlink", "rdev", "blksize", "blocks", "atimeMs"].map((field) => [
          field,
          0,
        ])
      ),
      atime: epoch,
      mtime: epoch,
      ctime: epoch,
      birthtime: epoch,
    };
    return Object.setPrototypeOf(zeroed, native.Stats.prototype);
  };
  const watchFile = (
    filename: NodeFs.PathLike,
    ...rest:
      | [NodeFs.StatsListener]
      | [(NodeFs.WatchFileOptions & { readonly bigint?: false }) | undefined, NodeFs.StatsListener]
  ): unknown => {
    const owner = processContext.getStore();
    if (owner === undefined || installed === undefined) {
      return rest.length === 1
        ? native.watchFile(filename, rest[0])
        : native.watchFile(filename, rest[0], rest[1]);
    }
    for (const poll of polls) if (!poll.owner.alive()) polls.delete(poll);
    const [options, listener] = rest.length === 1 ? [undefined, rest[0]] : rest;
    const file = resolve(String(filename));
    let poll = [...polls].find((each) => each.owner === owner && each.file === file);
    if (poll === undefined) {
      const made: FilePoll = {
        owner,
        file,
        listeners: new Set(),
        previous: statOf(file),
        timer: undefined,
      };
      const arm = (): void => {
        made.timer = owner.timer(
          () => {
            const previous = made.previous;
            const current = statOf(file);
            made.previous = current;
            arm();
            if (POLLED_STAT_FIELDS.some((field) => previous[field] !== current[field])) {
              for (const each of [...made.listeners]) each(current, previous);
            }
          },
          options?.interval ?? NODE_WATCH_FILE_INTERVAL_MS,
          { source: `watchFile ${file}` }
        );
      };
      arm();
      polls.add(made);
      poll = made;
    }
    poll.listeners.add(listener);
    const watcher = { ref: () => watcher, unref: () => watcher };
    return watcher;
  };
  const unwatchFile = (filename: NodeFs.PathLike, listener?: NodeFs.StatsListener): void => {
    const owner = processContext.getStore();
    if (owner === undefined || installed === undefined) {
      native.unwatchFile(filename, listener);
      return;
    }
    const file = resolve(String(filename));
    for (const poll of polls) {
      if (poll.owner !== owner || poll.file !== file) continue;
      if (listener === undefined) poll.listeners.clear();
      else poll.listeners.delete(listener);
      if (poll.listeners.size > 0) continue;
      poll.timer?.clear();
      polls.delete(poll);
    }
  };
  const wrapped: Record<string, unknown> = { ...native, watchFile, unwatchFile };
  Object.assign(wrapped, { default: wrapped });
  return wrapped as Module;
}

function abortError(signal: AbortSignal): Error {
  return Object.assign(new Error("The operation was aborted"), {
    name: "AbortError",
    code: "ABORT_ERR",
    cause: signal.reason,
  });
}

function waited<T>(
  arm: (done: () => void) => unknown,
  disarm: (handle: unknown) => void,
  value: T,
  signal: AbortSignal | undefined
): Promise<T> {
  if (signal?.aborted === true) return Promise.reject(abortError(signal));
  const { promise, resolve, reject } = Promise.withResolvers<T>();
  const aborted = (): void => {
    disarm(handle);
    if (signal !== undefined) reject(abortError(signal));
  };
  const handle = arm(() => {
    signal?.removeEventListener("abort", aborted);
    resolve(value);
  });
  signal?.addEventListener("abort", aborted, { once: true });
  return promise;
}

export function scheduledTimers<Module extends typeof NodeTimersPromises>(native: Module): Module {
  const inProcess = (): boolean => installed !== undefined && currentProcess() !== undefined;
  const setTimeout = (
    delay?: number,
    value?: unknown,
    options?: { readonly signal?: AbortSignal }
  ): Promise<unknown> =>
    inProcess()
      ? waited(
          (done) => globalThis.setTimeout(done, delay),
          (handle) => globalThis.clearTimeout(handle as Timer),
          value,
          options?.signal
        )
      : native.setTimeout(delay, value, options);
  const setImmediate = (
    value?: unknown,
    options?: { readonly signal?: AbortSignal }
  ): Promise<unknown> =>
    inProcess()
      ? waited(
          (done) => globalThis.setImmediate(done),
          (handle) => globalThis.clearImmediate(handle as NodeJS.Immediate),
          value,
          options?.signal
        )
      : native.setImmediate(value, options);
  const wrapped: Record<string, unknown> = {
    ...native,
    setTimeout,
    setImmediate,
  };
  Object.assign(wrapped, { default: wrapped });
  return wrapped as Module;
}

const REAL_FS = { ...NodeFs };

const REAL_FS_PROMISES = { ...NodeFsPromises };

const REAL_TIMERS_PROMISES = { ...NodeTimersPromises };

export function mockScheduledFileSystem(
  gate?: (name: string, args: readonly unknown[]) => string | undefined
): void {
  mock.module("node:fs/promises", () => scheduledFileSystem(REAL_FS_PROMISES, gate));
  afterAll(() => {
    mock.module("node:fs/promises", () => REAL_FS_PROMISES);
  });
}

export function mockScheduledFileWatch(): void {
  mock.module("node:fs", () => scheduledFileWatch(REAL_FS));
  afterAll(() => {
    mock.module("node:fs", () => REAL_FS);
  });
}

export function mockScheduledTimers(): void {
  mock.module("node:timers/promises", () => scheduledTimers(REAL_TIMERS_PROMISES));
  afterAll(() => {
    mock.module("node:timers/promises", () => REAL_TIMERS_PROMISES);
  });
}
