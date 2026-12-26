import { afterEach, expect, jest, test } from "bun:test";
import { act, cleanup, renderHook } from "@testing-library/react";

import { useDraftReveal } from "./useDraftReveal";

const HOLD_MS = 450;
const WAIT_MS = 3_000;

interface Press {
  readonly frame: string | undefined;
  readonly placeReady: boolean;
  readonly settled: string | undefined;
  readonly settledDrawn: boolean;
}

const streaming: Press = {
  frame: "Ship the rele",
  placeReady: false,
  settled: "Ship the release",
  settledDrawn: false,
};
const held: Press = {
  frame: undefined,
  placeReady: false,
  settled: "Ship the release",
  settledDrawn: true,
};

function reveal(first: Press) {
  return renderHook(
    (press: Press) =>
      useDraftReveal(press.frame, press.settled, press.settledDrawn, press.placeReady),
    { initialProps: first }
  );
}

afterEach(() => {
  cleanup();
  jest.useRealTimers();
});

test("the words of a draft are shown while they stream", () => {
  const hook = reveal(streaming);
  expect(hook.result.current).toEqual({ markdown: "Ship the rele", revealing: true });
  act(() => hook.rerender({ ...streaming, frame: "Ship the release" }));
  expect(hook.result.current).toEqual({ markdown: "Ship the release", revealing: true });
});

test("the place is given back in the frame the card draws the saved wording", () => {
  jest.useFakeTimers();
  const hook = reveal(streaming);
  act(() => hook.rerender({ ...held, placeReady: true }));
  act(() => jest.advanceTimersByTime(0));
  expect(hook.result.current.markdown).toBeUndefined();
});

test("a slot that never matches the editor hands back at the longest wait, not never", () => {
  jest.useFakeTimers();
  const hook = reveal(streaming);
  act(() => hook.rerender(held));
  act(() => jest.advanceTimersByTime(HOLD_MS - 1));
  expect(hook.result.current.markdown).toBe("Ship the release");
  act(() => jest.advanceTimersByTime(1));
  expect(hook.result.current.markdown).toBeUndefined();
});

test("a card that never draws the saved wording still hands back, at the cap", () => {
  jest.useFakeTimers();
  const hook = reveal(streaming);
  act(() => hook.rerender({ ...held, settledDrawn: false }));
  act(() => jest.advanceTimersByTime(WAIT_MS - 1));
  expect(hook.result.current.markdown).toBe("Ship the release");
  act(() => jest.advanceTimersByTime(1));
  expect(hook.result.current.markdown).toBeUndefined();
});

test("a refusal gives the place back with no wait, because there is no settled text", () => {
  jest.useFakeTimers();
  const hook = reveal(streaming);
  act(() => hook.rerender({ ...held, settled: undefined }));
  expect(hook.result.current.markdown).toBeUndefined();
});

test("a new Rewrite during the hold takes the place again and starts the wait over", () => {
  jest.useFakeTimers();
  const hook = reveal(streaming);
  act(() => hook.rerender(held));
  act(() => jest.advanceTimersByTime(HOLD_MS - 50));
  act(() => hook.rerender({ ...streaming, frame: "Ship it to" }));
  expect(hook.result.current).toEqual({ markdown: "Ship it to", revealing: true });
  act(() => jest.advanceTimersByTime(HOLD_MS));
  expect(hook.result.current.markdown).toBe("Ship it to");
  act(() => hook.rerender({ ...held, settled: "Ship it today" }));
  act(() => jest.advanceTimersByTime(HOLD_MS - 1));
  expect(hook.result.current.markdown).toBe("Ship it today");
  act(() => jest.advanceTimersByTime(1));
  expect(hook.result.current.markdown).toBeUndefined();
});

test("the editor's text arriving late is drawn, and the place still hands back once", () => {
  jest.useFakeTimers();
  const hook = reveal(streaming);
  act(() => hook.rerender(held));
  act(() => hook.rerender({ ...held, settled: "Ship the release today" }));
  expect(hook.result.current.markdown).toBe("Ship the release today");
  act(() => jest.advanceTimersByTime(HOLD_MS));
  expect(hook.result.current.markdown).toBeUndefined();
});

test("an answer or a close during the hold leaves no timer behind", () => {
  jest.useFakeTimers();
  const hook = reveal(streaming);
  act(() => hook.rerender(held));
  act(() => hook.unmount());
  expect(() => act(() => jest.advanceTimersByTime(WAIT_MS))).not.toThrow();
  expect(jest.getTimerCount()).toBe(0);
});
