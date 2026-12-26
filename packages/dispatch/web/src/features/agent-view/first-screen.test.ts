import { expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import type { KeyedMessage } from "./dispatch-marks";
import { firstScreenStart, useFirstScreen } from "./first-screen";

function turns(count: number): KeyedMessage[] {
  return Array.from({ length: count }, (_, index) => ({ id: `m${index}` }) as KeyedMessage);
}

const KEYS = turns(200).map(({ id }) => id);

test("the first screen is the newest turns, or reaches back to the reader's place", () => {
  expect(firstScreenStart(KEYS, null, 20)).toBe(180);
  expect(firstScreenStart(KEYS.slice(0, 12), null, 20)).toBe(0);
  expect(firstScreenStart(KEYS, { id: "m150", top: 0 }, 20)).toBe(150);
  expect(firstScreenStart(KEYS, { id: "m190", top: 0 }, 20)).toBe(180);
  expect(firstScreenStart(KEYS, { dispatchTurn: "m40", id: "d-unknown", top: 0 }, 20)).toBe(40);
  expect(firstScreenStart(KEYS, { id: "gone", top: 0 }, 20)).toBe(180);
});

test("a replay draws its newest turns first, then every turn, the earlier ones named as revealed", () => {
  const messages = turns(200);
  const { rerender, result } = renderHook(
    ({ replayed }) => useFirstScreen(messages, replayed, null),
    {
      initialProps: { replayed: false },
    }
  );
  expect(result.current.messages).toHaveLength(200);
  expect(result.current.showRest).toBeUndefined();

  rerender({ replayed: true });
  expect(result.current.messages.map(({ id }) => id)).toEqual(KEYS.slice(180));
  expect(result.current.revealed).toBeUndefined();

  act(() => result.current.showRest?.());
  expect(result.current.messages).toHaveLength(200);
  expect(result.current.showRest).toBeUndefined();
  expect([...(result.current.revealed ?? [])]).toEqual(KEYS.slice(0, 180));

  rerender({ replayed: true });
  expect(result.current.messages).toHaveLength(200);
});

test("a replay of a screen or less draws every turn at once", () => {
  const messages = turns(15);
  const { result } = renderHook(() => useFirstScreen(messages, true, null));
  expect(result.current.messages).toHaveLength(15);
  expect(result.current.showRest).toBeUndefined();
});
