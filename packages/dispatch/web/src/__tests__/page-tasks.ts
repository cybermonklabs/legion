import { expect, spyOn } from "bun:test";
import { act } from "@testing-library/react";

/** The zero-delay tasks held by `stepPageTasks`, with stepping, inspection and cleanup. */
export interface PageTasks {
  readonly stepUntil: (done: () => boolean) => void;
  readonly stepUntilError: () => unknown;
  readonly pending: () => number;
  readonly due: () => Map<number, number>;
  readonly run: (id: number) => void;
  readonly restore: () => void;
}

/** Holds zero-delay page timers for stepping inside `act`, while other timers run normally.
 *  With the engine warm, stored trees supply the parse answer synchronously, so stepping these
 *  timers alone advances their paint. `due` snapshots their ids and zero delays; `run` takes
 *  one by id without `act`, so callers can group tasks inside their own `act`. Restore in `finally`. */
export function stepPageTasks(): PageTasks {
  const tasks = new Map<number, () => void>();
  let nextId = -1;
  const nativeSetTimeout = window.setTimeout.bind(window);
  const nativeClearTimeout = window.clearTimeout;
  const schedule = spyOn(window, "setTimeout").mockImplementation(((
    callback: TimerHandler,
    delay?: number,
    ...args: unknown[]
  ) => {
    if (delay !== 0 || typeof callback !== "function") {
      return nativeSetTimeout(callback, delay, ...args);
    }
    const id = nextId--;
    tasks.set(id, () => callback(...args));
    return id;
  }) as typeof window.setTimeout);
  const cancel = spyOn(window, "clearTimeout").mockImplementation((id) => {
    if (typeof id !== "number" || !tasks.delete(id)) {
      Reflect.apply(nativeClearTimeout, window, [id]);
    }
  });
  const takeTask = (): (() => void) | undefined => {
    const task = tasks.entries().next().value;
    if (task === undefined) return;
    const [id, run] = task;
    tasks.delete(id);
    return run;
  };
  const stepUntil = (done: () => boolean): void => {
    for (let step = 0; step < 20 && !done(); step += 1) {
      const run = takeTask();
      if (run === undefined) break;
      act(run);
    }
    expect(done()).toBe(true);
  };
  const stepUntilError = (): unknown => {
    for (let step = 0; step < 20; step += 1) {
      const run = takeTask();
      if (run === undefined) break;
      let threw = false;
      let thrown: unknown;
      act(() => {
        try {
          run();
        } catch (error) {
          threw = true;
          thrown = error;
        }
      });
      if (threw) return thrown;
    }
    throw new Error("Expected a scheduled page task to throw.");
  };
  return {
    stepUntil,
    stepUntilError,
    pending: () => tasks.size,
    due: () => new Map([...tasks.keys()].map((id) => [id, 0] as const)),
    run: (id: number) => {
      const task = tasks.get(id);
      tasks.delete(id);
      task?.();
    },
    restore: () => {
      cancel.mockRestore();
      schedule.mockRestore();
    },
  };
}
