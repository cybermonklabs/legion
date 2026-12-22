import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { Switch } from "./Switch";

// A press on the switch or its label is the browser row's (consumer/controls.e2e.ts): happy-dom
// hands the click Base UI gives its hidden input back to the label's control without end.
test("a switch is named by its label and draws the state it is given", () => {
  const { rerender } = render(<Switch checked label="Live" />);
  const control = screen.getByRole("switch", { name: "Live" });
  expect(control.getAttribute("aria-checked")).toBe("true");
  rerender(<Switch checked={false} label="Live" />);
  expect(control.getAttribute("aria-checked")).toBe("false");
});

// Base UI 1.9.0's switch has no Enter handler of its own, so the caller's handler reads whether the
// guard kept Base UI's handling from the key.
test("Ctrl+Enter and Cmd+Enter on a switch reach the page around it, past Base UI's handling", () => {
  const keys: [string, boolean][] = [];
  render(
    <Switch
      label="Live"
      onKeyDown={(event) => keys.push([event.key, event.baseUIHandlerPrevented === true])}
    />
  );
  const control = screen.getByRole("switch", { name: "Live" });
  expect(fireEvent.keyDown(control, { key: "Enter", ctrlKey: true })).toBe(true);
  expect(fireEvent.keyDown(control, { key: "Enter", metaKey: true })).toBe(true);
  fireEvent.keyDown(control, { key: "Enter" });
  expect(keys).toEqual([
    ["Enter", true],
    ["Enter", true],
    ["Enter", false],
  ]);
});
