import { afterEach, expect, jest, test } from "bun:test";
import { act, cleanup, renderHook } from "@testing-library/react";

import { useDraftReveal } from "./useDraftReveal";

const HOLD_MS = 450;

interface Press {
  readonly frame: string | undefined;
  readonly holds: boolean;
  readonly settled: string | undefined;
}

function reveal(first: Press) {
  return renderHook((press: Press) => useDraftReveal(press.frame, press.settled, press.holds), {
    initialProps: first,
  });
}

afterEach(() => {
  cleanup();
  jest.useRealTimers();
});

test("a card that holds keeps the drawn words until the saved ones are drawn", () => {
  jest.useFakeTimers();
  const hook = reveal({ frame: "Ship the rele", holds: true, settled: undefined });
  expect(hook.result.current).toEqual({ markdown: "Ship the rele", revealing: true });
  act(() => hook.rerender({ frame: undefined, holds: true, settled: "Ship the release" }));
  expect(hook.result.current.markdown).toBe("Ship the release");
  act(() => jest.advanceTimersByTime(HOLD_MS - 1));
  expect(hook.result.current.markdown).toBe("Ship the release");
  act(() => jest.advanceTimersByTime(1));
  expect(hook.result.current.markdown).toBeUndefined();
});

test("a question inside a document holds nothing: the words end with the stream", () => {
  jest.useFakeTimers();
  const hook = reveal({ frame: "Ship the rele", holds: false, settled: undefined });
  expect(hook.result.current.markdown).toBe("Ship the rele");
  act(() => hook.rerender({ frame: undefined, holds: false, settled: "Ship the release" }));
  expect(hook.result.current.markdown).toBeUndefined();
  act(() => jest.advanceTimersByTime(HOLD_MS * 2));
  expect(hook.result.current.markdown).toBeUndefined();
  expect(jest.getTimerCount()).toBe(0);
});

test("each new frame is the words of the render it arrives in, before any effect runs", () => {
  const seen: (string | undefined)[] = [];
  const hook = renderHook(
    (press: Press) => {
      const reveal = useDraftReveal(press.frame, press.settled, press.holds);
      seen.push(reveal.markdown);
      return reveal;
    },
    { initialProps: { frame: "Ship", holds: true, settled: undefined } }
  );
  expect(seen[0]).toBe("Ship");
  hook.rerender({ frame: "Ship the", holds: true, settled: undefined });
  expect(seen.at(-1)).toBe("Ship the");
  hook.rerender({ frame: "Ship the release", holds: false, settled: undefined });
  expect(seen.at(-1)).toBe("Ship the release");
  expect(seen).not.toContain(undefined);
});

test("a question that holds nothing draws no words in the render its stream ends", () => {
  const seen: (string | undefined)[] = [];
  const hook = renderHook(
    (press: Press) => {
      const reveal = useDraftReveal(press.frame, press.settled, press.holds);
      seen.push(reveal.markdown);
      return reveal;
    },
    { initialProps: { frame: "Ship the rele", holds: false, settled: undefined } }
  );
  hook.rerender({ frame: undefined, holds: false, settled: "Ship the release" });
  expect(seen.at(-1)).toBeUndefined();
  expect(hook.result.current.markdown).toBeUndefined();
});
