import { afterEach, expect, jest, test } from "bun:test";
import { act, cleanup, renderHook } from "@testing-library/react";

import { useDraftReveal } from "./useDraftReveal";

interface Press {
  readonly frame: string | undefined;
  readonly placeReady: boolean;
  readonly settled: string | undefined;
  readonly settledDrawn: boolean;
}

const streaming: Press = {
  frame: "Ship the rele",
  placeReady: false,
  settled: undefined,
  settledDrawn: false,
};
const held: Press = {
  frame: undefined,
  placeReady: false,
  settled: "Ship the release",
  settledDrawn: true,
};

function reveal(first: Press) {
  const seen: (string | undefined)[] = [];
  const hook = renderHook(
    (press: Press) => {
      const shown = useDraftReveal(
        press.frame,
        press.settled,
        press.settledDrawn,
        press.placeReady
      );
      seen.push(shown.markdown);
      return shown;
    },
    { initialProps: first }
  );
  const firstOf = (press: Press): string | undefined => {
    const before = seen.length;
    act(() => hook.rerender(press));
    return seen[before];
  };
  return { firstOf, hook, seen };
}

afterEach(() => {
  cleanup();
  jest.useRealTimers();
});

test("each frame is the words of the render it arrives in", () => {
  const { firstOf, hook } = reveal(streaming);
  expect(hook.result.current).toEqual({ markdown: "Ship the rele", revealing: true });
  expect(firstOf({ ...streaming, frame: "Ship the release" })).toBe("Ship the release");
});

test("the words are held while the place is not ready, and given up when it is", () => {
  const { hook } = reveal(streaming);
  act(() => hook.rerender(held));
  expect(hook.result.current.markdown).toBe("Ship the release");
  act(() => hook.rerender({ ...held, placeReady: true }));
  expect(hook.result.current.markdown).toBeUndefined();
});

test("the words are held while the host has not drawn the saved wording", () => {
  const { hook } = reveal(streaming);
  act(() => hook.rerender({ ...held, placeReady: true, settledDrawn: false }));
  expect(hook.result.current.markdown).toBe("Ship the release");
  act(() => hook.rerender({ ...held, placeReady: true, settledDrawn: true }));
  expect(hook.result.current.markdown).toBeUndefined();
});

test("a stream that drops with no saved text leaves the words at once", () => {
  const { hook } = reveal(streaming);
  act(() =>
    hook.rerender({ frame: undefined, placeReady: false, settled: undefined, settledDrawn: false })
  );
  expect(hook.result.current.markdown).toBeUndefined();
});

test("no clock ends the hold: running every timer never gives the place back", () => {
  jest.useFakeTimers();
  const { hook } = reveal(streaming);
  act(() => hook.rerender(held));
  act(() => jest.advanceTimersByTime(10_000));
  expect(jest.getTimerCount()).toBe(0);
  expect(hook.result.current.markdown).toBe("Ship the release");
});

test("a new Rewrite during the hold takes the words again", () => {
  const { hook } = reveal(streaming);
  act(() => hook.rerender(held));
  act(() => hook.rerender({ ...streaming, frame: "Ship it to" }));
  expect(hook.result.current).toEqual({ markdown: "Ship it to", revealing: true });
  act(() => hook.rerender({ ...held, placeReady: true, settled: "Ship it today" }));
  expect(hook.result.current.markdown).toBeUndefined();
});

test("a refusal gives the words up once the host draws them and the place is ready", () => {
  const { hook } = reveal(streaming);
  act(() => hook.rerender({ ...held, placeReady: true, settled: "Should we ship?" }));
  expect(hook.result.current.markdown).toBeUndefined();
});

test("the saved text arriving late is drawn, and the words are given up once", () => {
  const { hook } = reveal(streaming);
  act(() => hook.rerender(held));
  act(() => hook.rerender({ ...held, settled: "Ship the release today" }));
  expect(hook.result.current.markdown).toBe("Ship the release today");
  act(() => hook.rerender({ ...held, placeReady: true, settled: "Ship the release today" }));
  expect(hook.result.current.markdown).toBeUndefined();
});
