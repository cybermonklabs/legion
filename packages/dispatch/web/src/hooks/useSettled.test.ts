import { expect, jest, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import { realClock } from "../__tests__/fake-clock";
import { useSettled } from "./useSettled";

test("a value settles once it has held still for the wait", () => {
  jest.useFakeTimers();
  const { rerender, result, unmount } = renderHook(({ value }) => useSettled(value, 100), {
    initialProps: { value: "a" },
  });
  try {
    expect(result.current).toBe("a");
    rerender({ value: "ab" });
    act(() => jest.advanceTimersByTime(60));
    rerender({ value: "abc" });
    act(() => jest.advanceTimersByTime(60));
    expect(result.current).toBe("a");
    act(() => jest.advanceTimersByTime(40));
    expect(result.current).toBe("abc");
  } finally {
    realClock();
    unmount();
  }
});

test("a value already settled arms no wait, at the mount or when it moves back", () => {
  jest.useFakeTimers();
  const { rerender, result, unmount } = renderHook(({ value }) => useSettled(value, 100), {
    initialProps: { value: "a" },
  });
  try {
    expect(jest.getTimerCount()).toBe(0);
    rerender({ value: "ab" });
    expect(jest.getTimerCount()).toBe(1);
    rerender({ value: "a" });
    expect(jest.getTimerCount()).toBe(0);
    expect(result.current).toBe("a");
  } finally {
    realClock();
    unmount();
  }
});

test("a wait of zero settles a value at once, and the next wait starts from it", () => {
  jest.useFakeTimers();
  const { rerender, result, unmount } = renderHook(
    ({ value }) => useSettled(value, value === "" ? 0 : 100),
    { initialProps: { value: "CORE-1" } }
  );
  try {
    rerender({ value: "" });
    expect(result.current).toBe("");
    rerender({ value: "x" });
    expect(result.current).toBe("");
    act(() => jest.advanceTimersByTime(100));
    expect(result.current).toBe("x");
  } finally {
    realClock();
    unmount();
  }
});
