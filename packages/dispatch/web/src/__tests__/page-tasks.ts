import { expect, spyOn } from "bun:test";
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
  // fact holds or no task is left, and counts none: how many tasks a paint takes is each task's
  // budget of this machine's time (`useRenderedMarkdown`'s `SLICE_MS`). A paint is finite, so
  // the tasks run out where its fact never comes.
  const stepUntil = (done: () => boolean): void => {
    while (!done()) {
      const run = takeTask();
      if (run === undefined) break;
      act(run);
    }
    expect(done()).toBe(true);
  };
  const stepUntilError = (): unknown => {
    for (;;) {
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
    restore: () => {
      cancel.mockRestore();
      schedule.mockRestore();
    },
  };
}
