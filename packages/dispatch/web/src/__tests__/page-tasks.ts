import { expect } from "bun:test";
import { timeLeft } from "@legion/test-fixtures/wait";
import { act } from "@testing-library/react";

/** Holds zero-delay page timers for stepping inside `act`, while other timers run normally.
 *  With the engine warm, stored trees supply the parse answer synchronously, so stepping these
 *  timers alone advances their paint. Restore the timers in a `finally` block. */
export function stepPageTasks() {
  // A paint that sets its next task forever is stepped hundreds of millions of times before the
  // row's deadline ends it, so a step keeps nothing of itself: the timers are plain functions,
  // since a spy keeps a record of every call, and the tasks wait in a plain array, since taking
  // the first of a Map through an iterator at each step kept storage that no collection freed
  // (about one JSC butterfly for every four steps).
  const tasks: { id: number; run: () => void }[] = [];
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
    tasks.push({ id, run: () => callback(...args) });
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

  // Steps the page's zero-delay tasks one at a time, in the order they were set, handing each to
  // `take` until `take` answers true or no task is left, and answers whether `take` stopped it.
  // The row's deadline is its only bound: how many tasks a paint takes is each task's budget of
  // this machine's time (`useRenderedMarkdown`'s `SLICE_MS`). The deadline is read before each
  // step (`timeLeft()`), since a paint that sets its next task forever keeps this loop from
  // yielding to any timer that could end it; there it fails with `gaveUp` and its counts.
  const stepTasks = (take: (run: () => void) => boolean, gaveUp: string): boolean => {
    let stepped = 0;
    for (;;) {
      if (timeLeft() === 0) {
        throw new Error(`${gaveUp}: ${stepped} page tasks stepped, ${tasks.length} left`);
      }
      const task = tasks.shift();
      if (task === undefined) return false;
      const stopped = take(task.run);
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
  return {
    stepUntil,
    stepUntilError,
    pending: () => tasks.length,
    restore: () => {
      putBack("clearTimeout", ownClearTimeout);
      putBack("setTimeout", ownSetTimeout);
    },
  };
}
