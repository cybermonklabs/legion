import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import { pressAsInputMethod } from "../__tests__/input-method-keys";
import { inputMethodKey } from "./inputMethodKey";

test("an input method's key is one marked composing or sent with keyCode 229, and no other", () => {
  const native = (init: KeyboardEventInit) =>
    inputMethodKey(new KeyboardEvent("keydown", { key: "Enter", ...init }));
  expect(native({ isComposing: true })).toBe(true);
  expect(native({ isComposing: false, keyCode: 229 })).toBe(true);
  expect(native({})).toBe(false);
  expect(native({ isComposing: false, keyCode: 13 })).toBe(false);
});

test("React's key event is read through its native event, the same three ways", () => {
  const read: boolean[] = [];
  const view = render(
    <input aria-label="Words" onKeyDown={(event) => read.push(inputMethodKey(event))} />
  );
  try {
    const field = view.getByLabelText("Words");
    pressAsInputMethod(field, "Enter");
    expect(read).toEqual([true, true, false]);
  } finally {
    view.unmount();
  }
});
