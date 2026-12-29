import { spyOn } from "bun:test";
import { act } from "@testing-library/react";
import { FRAME_WAIT_MS } from "../components/after-components";

export async function nextFrame(): Promise<void> {
  const done = Promise.withResolvers<void>();
  requestAnimationFrame(() => done.resolve());
  await done.promise;
}

export async function frameAndTasks(): Promise<void> {
  await nextFrame();
  for (const _ of [0, 1]) {
    const turn = Promise.withResolvers<void>();
    setTimeout(turn.resolve, 0);
    await turn.promise;
  }
}

export async function afterFrameAndTasks(): Promise<void> {
  await act(frameAndTasks);
}

/**
 * Holds every frame, and the timeout that stands in for one, until the returned function runs them.
 * `setTimeout` is replaced without a spy: Testing Library takes a mocked one for fake timers, and
 * then refuses each user event and `waitFor`.
 */
export function holdFrames(): () => Promise<void> {
  const ownTimeout = window.setTimeout;
  const realTimeout = ownTimeout.bind(window);
  const realClear = window.clearTimeout;
  const realCancel = window.cancelAnimationFrame.bind(window);
  const held = new Map<number, () => void>();
  let next = 0;
  const hold = (run: () => void): number => {
    next -= 1;
    held.set(next, run);
    return next;
  };
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation((callback) =>
    hold(() => callback(performance.now()))
  );
  window.setTimeout = ((handler: TimerHandler, delay?: number, ...rest: unknown[]) =>
    delay === FRAME_WAIT_MS && typeof handler === "function"
      ? hold(() => handler(...rest))
      : realTimeout(handler, delay, ...rest)) as typeof window.setTimeout;
  const cancels = [
    spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
      if (!held.delete(id)) realCancel(id);
    }),
    spyOn(window, "clearTimeout").mockImplementation((id) => {
      if (typeof id !== "number" || !held.delete(id)) Reflect.apply(realClear, window, [id]);
    }),
  ];
  return async () => {
    frames.mockRestore();
    window.setTimeout = ownTimeout;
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
