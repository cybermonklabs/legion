import { spyOn } from "bun:test";
import { act } from "@testing-library/react";
import { FRAME_WAIT_MS } from "../components/after-components";

/** One rendering frame. happy-dom runs animation frames as immediates, so this is one turn of the
 *  event loop. A row waits one out before it reads what a component does in a frame of its own: a
 *  margin's hold counts its relayout window in frames. */
export async function nextFrame(): Promise<void> {
  const done = Promise.withResolvers<void>();
  requestAnimationFrame(() => done.resolve());
  await done.promise;
}

/** A frame and then two zero-delay turns of the event loop: past what a component defers to a
 *  frame and a task after a press or a loss, as a component's armed hand-off ends a frame and a
 *  task after the last thing that keeps it live (`after-components.ts`'s `afterComponents`).
 *  The turns order this after those, and wait for no time to pass. Outside `act`, for a row that
 *  reads the hand-off itself (`focus-place.test.ts`). */
export async function frameAndTasks(): Promise<void> {
  await nextFrame();
  for (const _ of [0, 1]) {
    const turn = Promise.withResolvers<void>();
    setTimeout(turn.resolve, 0);
    await turn.promise;
  }
}

/** `frameAndTasks` inside `act`. A row waits it out where a control's hold, or the page around
 *  it, is to be read after that. */
export async function afterFrameAndTasks(): Promise<void> {
  await act(frameAndTasks);
}

/** Holds every animation frame the page asks for, and every timer of `FRAME_WAIT_MS` that stands
 *  in for one where none comes (`afterComponents`), until the returned call runs them inside
 *  `act`, but those cancelled meanwhile. A press whose write Dispatch refuses stays live until a
 *  frame and a task after the refusal (`armHandOff`), so what a row does before that call comes
 *  before that frame, under any load. Every other timer stays real. */
export function holdFrames(): () => Promise<void> {
  const realTimeout = window.setTimeout.bind(window);
  const realClear = window.clearTimeout;
  const realCancel = window.cancelAnimationFrame.bind(window);
  const held = new Map<number, () => void>();
  let next = 0;
  /** Keeps `run` under an id no real frame or timer has, so a cancel of it cancels nothing else. */
  const hold = (run: () => void): number => {
    next -= 1;
    held.set(next, run);
    return next;
  };
  const asked = [
    spyOn(window, "requestAnimationFrame").mockImplementation((callback) =>
      hold(() => callback(performance.now()))
    ),
    spyOn(window, "setTimeout").mockImplementation(((
      handler: TimerHandler,
      delay?: number,
      ...rest: unknown[]
    ) =>
      delay === FRAME_WAIT_MS && typeof handler === "function"
        ? hold(() => handler(...rest))
        : realTimeout(handler, delay, ...rest)) as typeof window.setTimeout),
  ];
  const cancels = [
    spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
      if (!held.delete(id)) realCancel(id);
    }),
    spyOn(window, "clearTimeout").mockImplementation((id) => {
      if (typeof id !== "number" || !held.delete(id)) Reflect.apply(realClear, window, [id]);
    }),
  ];
  return async () => {
    for (const spy of asked) spy.mockRestore();
    try {
      await act(async () => {
        for (const [id, run] of held) {
          held.delete(id);
          run();
        }
      });
    } finally {
      for (const spy of cancels) spy.mockRestore();
    }
  };
}
