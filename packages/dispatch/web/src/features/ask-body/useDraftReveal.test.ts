import { afterEach, expect, jest, test } from "bun:test";
import { act, cleanup, renderHook } from "@testing-library/react";

import { useDraftReveal } from "./useDraftReveal";

type Reveal = Parameters<typeof useDraftReveal>;

function observe(first: Reveal) {
  const renders: (string | undefined)[] = [];
  const hook = renderHook(
    (props: Reveal) => {
      const reveal = useDraftReveal(...props);
      renders.push(reveal.markdown);
      return reveal;
    },
    { initialProps: first }
  );
  return {
    result: hook.result,
    draw(props: Reveal) {
      const before = renders.length;
      hook.rerender(props);
      return renders[before];
    },
  };
}

afterEach(() => {
  cleanup();
  jest.useRealTimers();
});

test("new words are visible in the render that receives them", () => {
  const hook = observe(["Ship", undefined, "first"]);
  expect(hook.draw(["Ship the release", undefined, "first"])).toBe("Ship the release");
});

test("a plain card keeps the saved words drawn through its hold", () => {
  jest.useFakeTimers();
  const hook = observe(["Ship the rele", undefined, "first"]);
  hook.draw([undefined, "Ship the release", "first"]);
  expect(hook.result.current.markdown).toBe("Ship the release");
  act(() => jest.runOnlyPendingTimers());
  expect(hook.result.current.markdown).toBeUndefined();
});

test("the plain card's previous release cannot clear a new run", () => {
  jest.useFakeTimers();
  const hook = observe(["Ship it", undefined, "first"]);
  hook.draw([undefined, "Ship it today", "first"]);
  expect(hook.result.current.markdown).toBe("Ship it today");
  expect(hook.draw([undefined, undefined, "second"])).toBeUndefined();
  hook.draw(["Hold the release", undefined, "second"]);
  act(() => jest.runOnlyPendingTimers());
  expect(hook.result.current.markdown).toBe("Hold the release");
});

test("a block keeps its visible draft until the editor takes back its place", () => {
  jest.useFakeTimers();
  const hook = observe(["Ship the revised release", undefined, "first", "hold"]);
  expect(hook.draw([undefined, "Ship the release", "first", "hold"])).toBe(
    "Ship the revised release"
  );
  act(() => jest.runOnlyPendingTimers());
  expect(hook.result.current.markdown).toBe("Ship the revised release");
  expect(hook.draw([undefined, "Ship the release", "first", "release"])).toBeUndefined();
  expect(jest.getTimerCount()).toBe(0);
});

test("interrupting a block takes away the draft in that render and it cannot resume", () => {
  const hook = observe(["Ship it", undefined, "first", "hold"]);
  expect(hook.draw([undefined, undefined, "first", "release"])).toBeUndefined();
  expect(hook.draw([undefined, "Ship the release", "first", "hold"])).toBeUndefined();
});

test("a block's replacement run never inherits the outgoing draft", () => {
  const hook = observe(["Ship it", undefined, "first", "hold"]);
  hook.draw([undefined, "Ship it today", "first", "hold"]);
  expect(hook.draw([undefined, undefined, "second", "hold"])).toBeUndefined();
  expect(hook.draw(["Hold the release", undefined, "second", "hold"])).toBe("Hold the release");
});
