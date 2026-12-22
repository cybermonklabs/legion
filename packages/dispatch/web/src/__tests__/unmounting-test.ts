import { test as bunTest, type TestOptions } from "bun:test";
import { cleanup } from "@testing-library/react";

/** `body`, then the page unmounted inside act (`cleanup`), whether the body passed or threw. */
function unmountingAfter<Args extends unknown[]>(
  body: (...args: Args) => unknown
): (...args: Args) => Promise<void> {
  return async (...args) => {
    try {
      await body(...args);
    } finally {
      cleanup();
    }
  };
}

/**
 * `bun:test`'s `test`, and `test.each`, for a file whose page can still hold a real timer when a
 * row's body ends - a composer's 150 ms wait on its draft (`useSettled`), a frame that moves the
 * focus, a page's tick: each row's body ends by unmounting the page inside act, not in `afterEach`.
 * A row's last wait ends on a 0 ms timer of Testing Library's and the rest of the body runs in that
 * timer's microtasks, so a timer of the page due by then runs in the same pass of the event loop,
 * after the body and before `afterEach`, with the act environment on and no act scope open, and
 * React reports its update as one outside act (docs/testing/the-act-rule-of-a-dispatch-unit-test.md).
 * The unmount clears the timer first.
 */
export function test(label: string, body: () => unknown, options?: number | TestOptions): void {
  bunTest(label, unmountingAfter(body), options);
}

// `bun:test`'s own type: the table's rows reach the body as its overloads say, and the body is
// wrapped whatever they are.
test.each = ((table: readonly unknown[]) =>
  (label: string, body: (...args: unknown[]) => unknown, options?: number | TestOptions) =>
    bunTest.each([...table])(label, unmountingAfter(body), options)) as typeof bunTest.each;
