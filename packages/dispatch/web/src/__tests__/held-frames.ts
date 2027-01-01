import { spyOn } from "bun:test";
import { act } from "@testing-library/react";

export interface HeldFrames {
  readonly asked: () => number[];
  readonly restore: () => void;
  readonly run: (frames?: readonly number[]) => Promise<void>;
  readonly runNow: (frames?: readonly number[]) => void;
}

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
  const runNow = (frames: readonly number[] = [...asked.keys()]): void => {
    for (const frame of frames) {
      const callback = asked.get(frame);
      asked.delete(frame);
      callback?.(performance.now());
    }
  };
  return {
    asked: () => [...asked.keys()],
    restore: () => {
      request.mockRestore();
      cancel.mockRestore();
    },
    run: (frames) =>
      act(async () => {
        runNow(frames);
      }),
    runNow,
  };
}
