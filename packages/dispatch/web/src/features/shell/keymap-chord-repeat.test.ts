import { expect, test } from "bun:test";

import { createKeymap } from "./keymap";

test("holding the second press of a completed two-press key runs no action of that press alone", () => {
  const keymap = createKeymap({ strict: true });
  const ran: string[] = [];
  keymap.register("global", [
    {
      effect: "moves the reader",
      id: "test-two-press",
      keys: "u Shift+L",
      label: "Two-press key",
      run: () => {
        ran.push("two-press");
      },
    },
    {
      effect: "moves nothing",
      id: "test-second-press-alone",
      keys: "Shift+L",
      label: "Second press alone",
      run: () => {
        ran.push("alone");
      },
    },
  ]);
  const press = (key: string, code: string, given: { repeat?: boolean; shiftKey?: boolean }) => {
    const event = new KeyboardEvent("keydown", { cancelable: true, code, key, ...given });
    keymap.handleKeyDown(event);
    return event.defaultPrevented;
  };
  expect(press("u", "KeyU", {})).toBe(true);
  expect(press("L", "KeyL", { shiftKey: true })).toBe(true);
  expect(ran).toEqual(["two-press"]);
  expect(press("L", "KeyL", { repeat: true, shiftKey: true })).toBe(true);
  expect(press("L", "KeyL", { repeat: true, shiftKey: true })).toBe(true);
  expect(ran).toEqual(["two-press"]);
  expect(press("L", "KeyL", { shiftKey: true })).toBe(true);
  expect(ran).toEqual(["two-press", "alone"]);
});
