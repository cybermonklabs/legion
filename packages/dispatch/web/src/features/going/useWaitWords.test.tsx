import { expect, jest, test } from "bun:test";
import { renderHook } from "@testing-library/react";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { waitWords } from "./run-states";
import { useWaitWords } from "./useWaitWords";

const NOW = Date.parse("2026-12-06T12:00:00Z");

function drawn(until: string | undefined) {
  const drawings: (string | undefined)[] = [];
  const view = renderHook(
    ({ at }: { at: string | undefined }) => {
      const words = useWaitWords(at);
      drawings.push(words);
      return words;
    },
    { initialProps: { at: until } }
  );
  return { drawings, view };
}

test("a deadline already past draws no wait words, not even in the first drawing", async () => {
  await onFakeClock(async () => {
    jest.setSystemTime(NOW);
    const { drawings, view } = drawn(new Date(NOW - 1_000).toISOString());
    await tick(5_000);
    expect(drawings.length).toBeGreaterThan(0);
    expect(drawings.filter((words) => words !== undefined)).toEqual([]);
    view.unmount();
  });
});

test("a deadline ahead draws the wait words from the first drawing until it passes, then none", async () => {
  await onFakeClock(async () => {
    jest.setSystemTime(NOW);
    const until = new Date(NOW + 60_000).toISOString();
    const { drawings, view } = drawn(until);
    expect(drawings[0]).toBe(waitWords(until));
    await tick(59_000);
    expect(view.result.current).toBe(waitWords(until));
    await tick(1_000);
    expect(view.result.current).toBeUndefined();
    view.unmount();
  });
});

test("a new deadline after one passed draws the words again, and the passed one draws none", async () => {
  await onFakeClock(async () => {
    jest.setSystemTime(NOW);
    const first = new Date(NOW + 1_000).toISOString();
    const { view } = drawn(first);
    await tick(1_000);
    expect(view.result.current).toBeUndefined();
    const second = new Date(NOW + 30_000).toISOString();
    view.rerender({ at: second });
    expect(view.result.current).toBe(waitWords(second));
    view.rerender({ at: first });
    expect(view.result.current).toBeUndefined();
    view.rerender({ at: undefined });
    expect(view.result.current).toBeUndefined();
    view.unmount();
  });
});
