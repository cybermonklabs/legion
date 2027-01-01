import { setImmediate as turn } from "node:timers/promises";
import { settled, until } from "@legion/test-fixtures/wait";
import type { NativeClock, TimerOptions } from "../src/native/clock";

export interface ManualTimer {
  readonly name: string;
  readonly owner: string;
  readonly due: number;
  readonly keepsAlive: boolean;
  readonly site: string;
  readonly storeCall?: string;
}

interface DriveOptions {
  readonly owner?: string;
  readonly done?: () => boolean;
  readonly what?: string;
}

export interface ManualClock extends NativeClock {
  scope(label: string): NativeClock;
  pending(): readonly ManualTimer[];
  armed(
    name: string,
    options?: { readonly owner?: string; readonly due?: number }
  ): Promise<ManualTimer>;
  advance(to: number, options?: DriveOptions): Promise<void>;
  advanceUntil(
    what: string,
    done: () => boolean,
    options: { readonly within: number; readonly owner?: string }
  ): Promise<void>;
  mark(): number;
  since(mark: number): {
    readonly armed: readonly ManualTimer[];
    readonly fired: readonly ManualTimer[];
  };
  waiting(): string;
  violations(): readonly string[];
}

export function manualClock({
  start,
  storeCalls = () => [],
  storeCall = () => undefined,
}: {
  readonly start: number;
  readonly storeCalls?: () => readonly string[];
  readonly storeCall?: () => string | undefined;
}): ManualClock {
  let now = start;
  let running: string | undefined;
  let waiting = "idle";
  const timers = new Map<ManualTimer, () => void>();
  const journal: { readonly event: "armed" | "fired"; readonly timer: ManualTimer }[] = [];
  const failures: string[] = [];
  const arming = new Set<() => void>();
  const byDue = (): ManualTimer[] => [...timers.keys()].sort((a, b) => a.due - b.due);
  const state = (): string =>
    Bun.inspect({
      now,
      running,
      waiting,
      pending: byDue(),
      storeCalls: storeCalls(),
      violations: failures,
    });
  const check = (): void => {
    if (failures.length > 0) throw new Error(state());
  };
  const setTimer: NativeClock["setTimer"] = (ms, run, options) => {
    const call = storeCall();
    const frames = new Error().stack?.split("\n").slice(1) ?? [];
    const site =
      frames
        .find(
          (frame) => /\/packages\/[^/]+\/src\//.test(frame) && !frame.includes("/native/clock.ts:")
        )
        ?.trim() ??
      frames.find((frame) => !frame.includes("/manual-clock.ts:"))?.trim() ??
      "unknown site";
    const name = options?.name ?? `unnamed timer at ${site}`;
    if (call !== undefined) {
      const failure = `${call} armed ${name} (${ms} ms)`;
      failures.push(failure);
      for (const notify of arming) notify();
      throw new Error(failure);
    }
    const timer = {
      name,
      owner: options?.owner ?? "unowned",
      due: now + Math.max(ms, 0),
      keepsAlive: options?.keepsAlive ?? true,
      ...(call === undefined ? {} : { storeCall: call }),
      site,
    };
    timers.set(timer, run);
    journal.push({ event: "armed", timer });
    for (const notify of arming) notify();
    return () => {
      timers.delete(timer);
    };
  };

  const advance = async (
    to: number,
    { owner, done, what = `advance to ${to}` }: DriveOptions = {}
  ): Promise<void> => {
    if (running !== undefined) throw new Error(`the row already drives the clock: ${running}`);
    if (!Number.isFinite(to) || to < now) throw new Error(`cannot advance from ${now} to ${to}`);
    if (owner !== undefined && done === undefined)
      throw new Error(`the drive of ${owner} needs a settlement fact`);
    running = what;
    try {
      for (;;) {
        check();
        const open = storeCalls();
        if (open.length > 0) {
          waiting = `store calls: ${open.join(", ")}`;
          await until(`${what}: ${waiting}`, () => {
            check();
            return storeCalls().length === 0;
          });
        }
        await turn();
        check();
        if (storeCalls().length > 0) continue;
        if (done?.() === true) return;
        const due = byDue();
        const owned =
          owner === undefined ? undefined : due.find((timer) => timer.owner.startsWith(owner));
        const limit = owner === undefined ? to : Math.min(to, owned?.due ?? now);
        const next = due[0];
        if (next !== undefined && next.due <= limit) {
          const run = timers.get(next);
          timers.delete(next);
          now = next.due;
          journal.push({ event: "fired", timer: next });
          run?.();
          continue;
        }
        if (done === undefined || owned !== undefined) {
          now = to;
          return;
        }
        if (owner === undefined) now = to;
        const mark = journal.length;
        waiting = owner === undefined ? `fact: ${what}` : `owner ${owner}: a real step`;
        await until(`${what}: ${waiting}`, () => {
          check();
          return done() || journal.length !== mark;
        });
      }
    } catch (error) {
      throw new Error(`${error instanceof Error ? error.message : String(error)}\n${state()}`, {
        cause: error,
      });
    } finally {
      running = undefined;
      waiting = "idle";
    }
  };

  return {
    now: () => now,
    setTimer,
    scope: (label) => ({
      now: () => now,
      setTimer: (ms, run, options?: TimerOptions) =>
        setTimer(ms, run, { ...options, owner: `${label}/${options?.owner ?? "unowned"}` }),
    }),
    pending: byDue,
    async armed(name, { owner, due } = {}) {
      const report = Promise.withResolvers<ManualTimer>();
      const notify = (): void => {
        try {
          check();
          const timer = byDue().find(
            (entry) =>
              entry.name === name &&
              (owner === undefined || entry.owner.startsWith(owner)) &&
              (due === undefined || entry.due === due)
          );
          if (timer !== undefined) report.resolve(timer);
        } catch (error) {
          report.reject(error);
        }
      };
      arming.add(notify);
      notify();
      try {
        return await settled(`the ${name} timer to arm`, report.promise);
      } catch (error) {
        throw new Error(`${error instanceof Error ? error.message : String(error)}\n${state()}`, {
          cause: error,
        });
      } finally {
        arming.delete(notify);
      }
    },
    advance,
    async advanceUntil(what, done, { within, owner }) {
      await advance(now + within, { what, done, ...(owner === undefined ? {} : { owner }) });
      if (!done()) throw new Error(`${what} did not happen within ${within} ms\n${state()}`);
    },
    mark: () => journal.length,
    since(mark) {
      const entries = journal.slice(mark);
      return {
        armed: entries.filter(({ event }) => event === "armed").map(({ timer }) => timer),
        fired: entries.filter(({ event }) => event === "fired").map(({ timer }) => timer),
      };
    },
    waiting: () => waiting,
    violations: () => [...failures],
  };
}
