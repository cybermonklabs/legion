import { expect, jest, spyOn, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: Safari's pointer click focuses no button; fireEvent.click dispatches a click without moving focus, where user-event focuses the clicked button itself.
import { fireEvent, render, screen } from "@testing-library/react";
import { createElement } from "react";

import { focusedPress } from "./held-press";

// Safari's pointer click focuses no button (`ControlRow.tsx`), and `fireEvent.click` dispatches a
// click without moving focus the same way. With focus starting on `document.body`, a live
// `focusedPress` button focuses itself with `preventScroll: true` before running its press once,
// leaving focus on the button when the press does not move it elsewhere.
test("a live focusedPress button focuses itself without scrolling and calls its press once on click", () => {
  const focusedDuringPress: { current: Element | null } = { current: null };
  const press = jest.fn(() => {
    focusedDuringPress.current = document.activeElement;
  });
  const view = render(
    createElement("button", { ...focusedPress(false, press), type: "button" }, "Move up")
  );
  const button = screen.getByRole("button", { name: "Move up" });
  const focus = spyOn(button, "focus");
  try {
    document.body.focus();
    expect(document.activeElement).toBe(document.body);

    // A Safari-style click must move no focus, so the live button's focusedPress must focus it itself.
    fireEvent.click(button);

    expect(press).toHaveBeenCalledTimes(1);
    expect(focusedDuringPress.current).toBe(button);
    expect(focus).toHaveBeenCalledWith({ preventScroll: true });
    expect(button).toHaveFocus();
    expect(button).not.toHaveAttribute("aria-disabled");
  } finally {
    focus.mockRestore();
    view.unmount();
  }
});

// While held, a `focusedPress` button carries `aria-disabled="true"`, calls no press on click,
// and still takes the focus from `document.body` with `preventScroll: true`.
test("a held focusedPress button sets aria-disabled, calls no press, and focuses itself without scrolling on click", () => {
  const press = jest.fn();
  const view = render(
    createElement("button", { ...focusedPress(true, press), type: "button" }, "Move up")
  );
  const button = screen.getByRole("button", { name: "Move up" });
  const focus = spyOn(button, "focus");
  try {
    document.body.focus();
    expect(document.activeElement).toBe(document.body);
    expect(button).toHaveAttribute("aria-disabled", "true");

    // A Safari-style click must move no focus, so even the held button's focusedPress must focus it itself.
    fireEvent.click(button);

    expect(press).not.toHaveBeenCalled();
    expect(focus).toHaveBeenCalledWith({ preventScroll: true });
    expect(button).toHaveFocus();
    expect(button).toHaveAttribute("aria-disabled", "true");
  } finally {
    focus.mockRestore();
    view.unmount();
  }
});
