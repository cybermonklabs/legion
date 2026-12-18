import { expect, spyOn } from "bun:test";
import { timeLeft } from "@legion/test-fixtures/wait";
import { act } from "@testing-library/react";

/** Holds zero-delay page timers for stepping inside `act`, while other timers run normally.
 *  With the engine warm, stored trees supply the parse answer synchronously, so stepping these
 *  timers alone advances their paint. Restore the timers in a `finally` block. */
export function stepPageTasks() {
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
  // Each steps the page's zero-delay tasks one at a time, in the order they were set, until its
  // fact holds or no task is left, with the row's deadline as its only bound: how many tasks a
  // paint takes is each task's budget of this machine's time (`useRenderedMarkdown`'s
  // `SLICE_MS`). The deadline is read before each step (`timeLeft()`), since a paint that sets
  // its next task forever keeps this loop from yielding to any timer that could end it.
  const stepUntil = (done: () => boolean): void => {
    let stepped = 0;
    while (!done()) {
      if (timeLeft() === 0) {
        throw new Error(
          `stepUntil gave up waiting for ${String(done)} at the row's deadline: ` +
            `${stepped} page tasks stepped, ${tasks.size} left`
        );
      }
      const run = takeTask();
      if (run === undefined) break;
      act(run);
      stepped += 1;
    }
    expect(done()).toBe(true);
  };
  const stepUntilError = (): unknown => {
    let stepped = 0;
    for (;;) {
      if (timeLeft() === 0) {
        throw new Error(
          `no page task threw before the row's deadline: ${stepped} page tasks stepped, ` +
            `${tasks.size} left`
        );
      }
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
      stepped += 1;
      if (threw) return thrown;
    }
    throw new Error("Expected a scheduled page task to throw.");
  };
  return {
    stepUntil,
    stepUntilError,
    pending: () => tasks.size,
    restore: () => {
      cancel.mockRestore();
      schedule.mockRestore();
    },
  };
}
