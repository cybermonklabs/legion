import { expect } from "bun:test";
import { timeLeft } from "@legion/test-fixtures/wait";
import { act } from "@testing-library/react";
import { onRealTurns } from "./fake-clock";

export interface PageTasks {
  land(what: string, delivery: Promise<unknown>): Promise<void>;
  pending(): number;
  restore(): void;
  stepUntil(done: () => boolean): void;
  stepUntilError(): unknown;
}

export function stepPageTasks(): PageTasks {
  const tasks: { id: number; outside: boolean; run: () => void }[] = [];
  let stepping = false;
  let nextId = -1;
  const ownSetTimeout = Object.getOwnPropertyDescriptor(window, "setTimeout");
  const ownClearTimeout = Object.getOwnPropertyDescriptor(window, "clearTimeout");
  const nativeSetTimeout = window.setTimeout.bind(window);
  const nativeClearTimeout = window.clearTimeout.bind(window);
  const schedule = ((callback: TimerHandler, delay?: number, ...args: unknown[]) => {
    if (delay !== 0 || typeof callback !== "function") {
      return nativeSetTimeout(callback, delay, ...args);
    }
    const id = nextId--;
    tasks.push({ id, outside: !stepping, run: () => callback(...args) });
    return id;
  }) as typeof window.setTimeout;
  const cancel = ((id?: number) => {
    const at = tasks.findIndex((task) => task.id === id);
    if (at >= 0) tasks.splice(at, 1);
    else nativeClearTimeout(id);
  }) as typeof window.clearTimeout;
  Object.defineProperty(window, "setTimeout", {
    configurable: true,
    value: schedule,
    writable: true,
  });
  Object.defineProperty(window, "clearTimeout", {
    configurable: true,
    value: cancel,
    writable: true,
  });
  const putBack = (name: "clearTimeout" | "setTimeout", own: PropertyDescriptor | undefined) => {
    if (own === undefined) Reflect.deleteProperty(window, name);
    else Object.defineProperty(window, name, own);
  };

  const stepTasks = (take: (run: () => void) => boolean, gaveUp: string): boolean => {
    let stepped = 0;
    for (;;) {
      if (timeLeft() === 0) {
        throw new Error(`${gaveUp}: ${stepped} page tasks stepped, ${tasks.length} left`);
      }
      const task = tasks.shift();
      if (task === undefined) return false;
      stepping = true;
      let stopped: boolean;
      try {
        stopped = take(task.run);
      } finally {
        stepping = false;
      }
      stepped += 1;
      if (stopped) return true;
    }
  };
  const stepUntil = (done: () => boolean): void => {
    if (!done()) {
      stepTasks(
        (run) => {
          act(run);
          return done();
        },
        `stepUntil gave up waiting for ${String(done)} at the row's deadline`
      );
    }
    expect(done()).toBe(true);
  };
  const stepUntilError = (): unknown => {
    let thrown: unknown;
    const threw = stepTasks((run) => {
      let failed = false;
      act(() => {
        try {
          run();
        } catch (error) {
          failed = true;
          thrown = error;
        }
      });
      return failed;
    }, "no page task threw before the row's deadline");
    if (threw) return thrown;
    throw new Error("Expected a scheduled page task to throw.");
  };
  const land = async (what: string, delivery: Promise<unknown>): Promise<void> => {
    const outcome: { settled: boolean; failure?: { error: unknown } } = { settled: false };
    void delivery.then(
      () => {
        outcome.settled = true;
      },
      (error: unknown) => {
        outcome.failure = { error };
        outcome.settled = true;
      }
    );
    await onRealTurns(() => outcome.settled, `${what} to land`, {
      each: () => {
        let left = 0;
        for (const [at, task] of tasks.entries()) {
          if (task.outside) left = at + 1;
        }
        if (left === 0) return;
        stepTasks((run) => {
          act(run);
          left -= 1;
          return left === 0;
        }, `${what} had not landed at the row's deadline`);
      },
      state: () => `${tasks.length} page tasks held`,
    });
    if (outcome.failure !== undefined) throw outcome.failure.error;
  };
  return {
    land,
    stepUntil,
    stepUntilError,
    pending: () => tasks.length,
    restore: () => {
      putBack("clearTimeout", ownClearTimeout);
      putBack("setTimeout", ownSetTimeout);
    },
  };
}
