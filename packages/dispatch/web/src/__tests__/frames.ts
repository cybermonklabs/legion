import { act } from "@testing-library/react";

/** One rendering frame. happy-dom runs animation frames as immediates, so this is one turn of the
 *  event loop. A row waits one out before it reads what a component does in a frame of its own: a
 *  margin's hold counts its relayout window in frames. */
export async function nextFrame(): Promise<void> {
  const done = Promise.withResolvers<void>();
  requestAnimationFrame(() => done.resolve());
  await done.promise;
}

/** One zero-delay turn of the event loop: the promise itself, so a caller that awaits it waits no
 *  microtask more than the turn. */
function nextTask(): Promise<void> {
  const turn = Promise.withResolvers<void>();
  setTimeout(turn.resolve, 0);
  return turn.promise;
}

/** A frame and then two zero-delay turns of the event loop: past what a component defers to a
 *  frame and a task after a press or a loss, as a component's armed hand-off ends a frame and a
 *  task after the last thing that keeps it live (`focus-place.ts`'s `afterComponents`). The turns
 *  order this after those, and wait for no time to pass. Outside `act`, for a row that reads the
 *  hand-off itself (`focus-place.test.ts`). */
export async function frameAndTasks(): Promise<void> {
  await nextFrame();
  for (const _ of [0, 1]) await nextTask();
}

/** `frameAndTasks` inside `act`. A row waits it out where a control's hold, or the page around
 *  it, is to be read after that. */
export async function afterFrameAndTasks(): Promise<void> {
  await act(frameAndTasks);
}

/** Past the first measure of a foot element just mounted (`hooks/useFootInset.ts`). happy-dom's
 *  `ResizeObserver` never reports, so the hook measures the element at the end of the first frame,
 *  in a task after it. The foot pass that measure asks for runs at the next frame (`nextFrame`).
 *  Outside `act`; a row inside one awaits `act(afterFirstFootMeasure)`. */
export async function afterFirstFootMeasure(): Promise<void> {
  await nextFrame();
  await nextTask();
}
