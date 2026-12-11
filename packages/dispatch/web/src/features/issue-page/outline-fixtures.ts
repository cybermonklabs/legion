import { expect, jest, spyOn } from "bun:test";
import { act, waitFor } from "@testing-library/react";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import type { Comment } from "../../api/types";
import { KEY } from "../decision-card/decision-fixture";
import { ROW_PAINT_PENDING_ATTRIBUTE } from "./row-paint";

/**
 * What the outline's unit tests share (`IssueTree.test.tsx`, `outline-reads.test.tsx`, and the
 * stage's tests): frames and timers run by hand (`framesByHand`, `timersByHand`), the
 * comments the comments' read answers for the fixtures' issue (`issueDetails`), a wait inside
 * `act`, the boxes of a page happy-dom lays nothing out for (`htmlBoxes`, and `layOut` for a
 * row's cut), the wait for the outline's drawing queue (`waitForRows`), for a test that reads
 * the outline's rows once all of them are drawn, and the ordered cleanup (`cleanUpInOrder`).
 */

/** Lets `ms` pass inside `act`, after `first` where given, and React draw what changed by then. */
export function waitInAct(ms: number, first?: () => void): Promise<void> {
  return act(async () => {
    first?.();
    const waited = Promise.withResolvers<void>();
    setTimeout(waited.resolve, ms);
    await waited.promise;
  });
}

/** Runs every one of `steps` in order, each even where a step before it threw, as nested
 *  `finally` blocks run them, then throws what the last step to throw threw, `undefined`
 *  included. A case lists what it took in the order it gives it back: its outline first, then
 *  the clock, the frames and the reads the outline could still use
 *  (docs/testing/a-dispatch-unit-test-ends-with-the-outline-drawn.md). */
export function cleanUpInOrder(...steps: (() => void)[]): void {
  let failed = false;
  let failure: unknown;
  for (const step of steps) {
    try {
      step();
    } catch (error) {
      failed = true;
      failure = error;
    }
  }
  if (failed) throw failure;
}

/** Waits until the outline has drawn every row it holds, without running its focus frames by
 *  hand. Its queue (`row-paint.ts`) draws in zero-delay tasks, so where those have stopped the
 *  wait fails at once and says why (`zeroDelayTimersRun`), rather than at its row's deadline. */
export async function waitForRows(container: HTMLElement): Promise<void> {
  // On a fake clock the wait below moves the clock itself, which runs those tasks. The probe
  // runs inside `act`, as `waitFor` does, since the row draws its timers let run update React.
  if (!jest.isFakeTimers()) await act(() => zeroDelayTimersRun());
  await waitFor(() => expectRowsDrawn(container));
}

/** Checks that no outline in `container` holds a row it has not drawn yet (`row-paint.ts`). */
function expectRowsDrawn(container: HTMLElement): void {
  expect(
    container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`),
    "the outline still holds rows it has not drawn (`row-paint.ts`)"
  ).toBeNull();
}

/**
 * Resolves once a zero-delay timer runs, and fails if a 10 ms timer set after it runs first.
 * happy-dom runs every zero-delay timer from one timer of its own, which it sets for the first of
 * them and replaces only once that one fires (`BrowserWindow.setTimeout`'s `#zeroDelayTimeout`,
 * happy-dom 20.14.0). Where that timer was set on a fake clock the test then took away, it never
 * fires, and neither does any zero-delay timer set after it in the file: the outline's row
 * draws, a user-event press, and the end of every `waitFor`.
 */
function zeroDelayTimersRun(): Promise<void> {
  const { promise, reject, resolve } = Promise.withResolvers<void>();
  let late: number | undefined;
  window.setTimeout(() => {
    window.clearTimeout(late);
    resolve();
  }, 0);
  // Where the zero-delay timer ran first, it took this one away, so no case is left a timer.
  late = window.setTimeout(() => {
    reject(
      new Error(
        "happy-dom runs no zero-delay timer any more: the one it runs them from was set on a " +
          "fake clock an earlier case took away without first unmounting its outline " +
          "(`realClock`), so the outline can never draw its rows"
      )
    );
  }, 10);
  return promise;
}

/** Gives each HTML element the box `box` returns, read with the element as `this`, and every
 *  other element the box it had. The spy is on `Element.prototype`, which owns the method: one on
 *  `HTMLElement.prototype` leaves an own copy there once restored, which hides every later spy on
 *  `Element` (docs/testing/a-dispatch-unit-test-runs-in-random-order.md). */
export function htmlBoxes(box: (this: HTMLElement) => DOMRect) {
  const real = Element.prototype.getBoundingClientRect;
  return spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this instanceof HTMLElement ? box.call(this) : real.call(this);
  });
}

/** Lays every HTML element out `height` px tall and 600 px wide, with a `scrollHeight` of
 *  `height`, until the answer is called, as `NodeRow.drawn.test.tsx` lays a row out: no DOM of a
 *  unit test lays anything out, and a row's cut reads its words' own boxes (`NodeRow.tsx`'s
 *  `measureClamp`), so a case that shows a statement or a cell drawn whole lays its words out
 *  taller than a cut at six lines would leave them. */
export function layOut(height: number): () => void {
  const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
  Object.defineProperty(HTMLElement.prototype, "scrollHeight", {
    configurable: true,
    get: () => height,
  });
  const box = htmlBoxes(() => new DOMRect(0, 0, 600, height));
  return () => {
    cleanUpInOrder(
      () => {
        if (own === undefined) Reflect.deleteProperty(HTMLElement.prototype, "scrollHeight");
        else Object.defineProperty(HTMLElement.prototype, "scrollHeight", own);
      },
      () => box.mockRestore()
    );
  };
}

/** The frames a case holds and runs by hand (`framesByHand`). */
export interface HeldFrames {
  readonly asked: () => number[];
  readonly restore: () => void;
  readonly run: (frames?: readonly number[]) => Promise<void>;
}

/** Holds every frame asked for from here on until `run` runs them - the ones named, or every one
 *  still asked for - as the next frame would; a frame cancelled first is not run. `asked` names
 *  the frames asked for and not run yet, and `restore` gives the frames back to happy-dom. */
export function framesByHand(): HeldFrames {
  const asked = new Map<number, FrameRequestCallback>();
  let last = 0;
  const request = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    last += 1;
    asked.set(last, callback);
    return last;
  });
  const cancel = spyOn(window, "cancelAnimationFrame").mockImplementation((frame) => {
    asked.delete(frame);
  });
  return {
    asked: () => [...asked.keys()],
    restore: () =>
      cleanUpInOrder(
        () => request.mockRestore(),
        () => cancel.mockRestore()
      ),
    run: (frames = [...asked.keys()]) =>
      act(async () => {
        for (const frame of frames) {
          const callback = asked.get(frame);
          asked.delete(frame);
          callback?.(performance.now());
        }
      }),
  };
}

/** Timers held by one test until they run or their owner clears them (`timersByHand`). */
export interface HeldTimers {
  readonly due: () => Map<number, number>;
  readonly run: (timer: number) => void;
  readonly restore: () => void;
}

/** Holds timers set through `window.setTimeout` until `run` runs them or `restore` gives the
 *  window its timers back. `due` names each held timer not run or cleared yet and its delay.
 *  Timers set before this hold are cleared by the window's own `clearTimeout`. */
export function timersByHand(): HeldTimers {
  const held = new Map<number, { delay: number; handler: TimerHandler }>();
  // Negative ids cannot name a timer the window set before this hold.
  let last = 0;
  const nativeClearTimeout = window.clearTimeout;
  const set = spyOn(window, "setTimeout").mockImplementation(((
    handler: TimerHandler,
    delay?: number
  ) => {
    last -= 1;
    held.set(last, { delay: delay ?? 0, handler });
    return last;
  }) as typeof window.setTimeout);
  const clear = spyOn(window, "clearTimeout").mockImplementation((id) => {
    if (typeof id !== "number" || !held.delete(id)) Reflect.apply(nativeClearTimeout, window, [id]);
  });
  return {
    due: () => new Map([...held].map(([timer, { delay }]) => [timer, delay] as const)),
    run: (timer) => {
      const handler = held.get(timer)?.handler;
      held.delete(timer);
      if (typeof handler === "function") handler();
    },
    restore: () =>
      cleanUpInOrder(
        () => clear.mockRestore(),
        () => set.mockRestore()
      ),
  };
}

/** A comment as the comments' read answers it, `at` the minute of the hour it was written in:
 *  `reply_to` is the head of the thread it answers, and `author` alice where none is given. */
export function readComment(
  id: string,
  at: number,
  reply_to: string | null = null,
  author: Comment["author"] = { id: "alice", kind: "user" }
): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    answers: reply_to,
    ask_id: null,
    author,
    body: `The words of ${id}.`,
    created_at: `2026-11-05T01:${String(at).padStart(2, "0")}:00Z`,
    edited_at: null,
    id,
    issue_key: KEY,
    reply_to,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

/** Two threads of the issue, each a head and one reply under it. */
export const TWO_THREADS: readonly Comment[] = [
  readComment("head-a", 1),
  readComment("reply-a", 2, "head-a"),
  readComment("head-b", 3),
  readComment("reply-b", 4, "head-b"),
];
