import { expect } from "bun:test";
import { timeLeft } from "@legion/test-fixtures/wait";
import { act } from "@testing-library/react";
import { onRealTurns } from "./fake-clock";

/** The page's zero-delay tasks as `stepPageTasks` holds them, and how a row steps them. */
export interface PageTasks {
  land(what: string, delivery: Promise<unknown>): Promise<void>;
  pending(): number;
  restore(): void;
  stepUntil(done: () => boolean): void;
  stepUntilError(): unknown;
}

/** Holds zero-delay page timers for stepping inside `act`, while other timers run normally.
 *  With the engine warm, stored trees supply the parse answer synchronously, so stepping these
 *  timers alone advances their paint; a faked worker's answer lands through `land`. Restore the
 *  timers in a `finally` block. */
export function stepPageTasks(): PageTasks {
  // A paint that sets its next task forever is stepped hundreds of millions of times before the
  // row's deadline ends it, so a step keeps nothing of itself: the timers are plain functions,
  // since a spy keeps a record of every call, and the tasks wait in a plain array, since taking
  // the first of a Map through an iterator at each step kept storage that no collection freed
  // (about one JSC butterfly for every four steps).
  //
  // A task set outside a step comes from what the row waits on through real turns, such as a
  // faked worker's answer (`parse-worker-fixture.ts`), which is parsed in promises and delivered
  // on a zero-delay task of its own; a task a step sets is the page's own next one.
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
  // Lands `delivery` while the clock holds the page's tasks: it takes real turns, so the
  // delivery's promises go on, and once a task set outside a step is held it steps the held
  // tasks in order up to that one, until the delivery has settled. A paint the row holds goes on
  // only by the tasks set ahead of the delivery's, as it would on the real clock.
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
