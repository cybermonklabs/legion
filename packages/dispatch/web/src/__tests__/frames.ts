import { setImmediate } from "node:timers/promises";
import { act } from "@testing-library/react";

/** One rendering frame. happy-dom runs animation frames as immediates, so this is one turn of the
 *  event loop. A row waits one out before it reads what a component does in a frame of its own: a
 *  margin's hold counts its relayout window in frames. */
export async function nextFrame(): Promise<void> {
  const done = Promise.withResolvers<void>();
  requestAnimationFrame(() => done.resolve());
  await done.promise;
}

/** A rendering frame followed by two turns of the event loop. To run a product timer, arm
 *  it on the fake clock and advance that clock instead. */
export async function frameAndTasks(): Promise<void> {
  await nextFrame();
  await setImmediate();
  await setImmediate();
}

/** `frameAndTasks` inside `act`. A row waits it out where a control's hold, or the page around
 *  it, is to be read after that. */
export async function afterFrameAndTasks(): Promise<void> {
  await act(frameAndTasks);
}
