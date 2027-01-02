import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { Switch } from "./Switch";

test("a switch is named by its label and draws the state it is given", () => {
  const { rerender } = render(<Switch checked label="Live" />);
  const control = screen.getByRole("switch", { name: "Live" });
  expect(control.getAttribute("aria-checked")).toBe("true");
  rerender(<Switch checked={false} label="Live" />);
  expect(control.getAttribute("aria-checked")).toBe("false");
});

test("a switch is the button of its label that carries the choice mark, as the theme's floor rule reads it", () => {
  render(<Switch label="Live" />);
  const control = screen.getByRole("switch", { name: "Live" });
  expect(control.matches("label > button[data-design-choice]")).toBe(true);
});

test("Ctrl+Enter and Cmd+Enter on a switch reach the page around it, past Base UI's handling", () => {
  const keys: [string, boolean][] = [];
  render(
    <Switch
      label="Live"
      onKeyDown={(event) => keys.push([event.key, event.baseUIHandlerPrevented === true])}
    />
  );
  const control = screen.getByRole("switch", { name: "Live" });
  fireEvent.keyDown(control, { key: "Enter", ctrlKey: true });
  fireEvent.keyDown(control, { key: "Enter", metaKey: true });
  fireEvent.keyDown(control, { key: "Enter" });
  expect(keys).toEqual([
    ["Enter", true],
    ["Enter", true],
    ["Enter", false],
  ]);
});

test("a switch cancels the repeats of a held Enter, after its caller hears them, and no other key", () => {
  const heard: boolean[] = [];
  render(<Switch label="Live" onKeyDown={(event) => heard.push(event.defaultPrevented)} />);
  const control = screen.getByRole("switch", { name: "Live" });
  const goesOn = (init: { key: string; repeat?: boolean }) => fireEvent.keyDown(control, init);
  expect(goesOn({ key: "Enter" }), "the first press of Enter is cancelled").toBe(true);
  expect(goesOn({ key: "Enter", repeat: true }), "a repeat of Enter presses again").toBe(false);
  expect(goesOn({ key: "Tab", repeat: true }), "a held Tab is cancelled").toBe(true);
  expect(heard, "the caller heard a key the switch had already cancelled").toEqual([
    false,
    false,
    false,
  ]);
});

test("a held switch takes no press", () => {
  for (const own of [{ "aria-disabled": true }, { readOnly: true }] as const) {
    const calls: string[] = [];
    const { unmount } = render(
      <Switch
        {...own}
        label="Live"
        onCheckedChange={() => calls.push("changed")}
        onClick={() => calls.push("pressed")}
      />
    );
    fireEvent.click(screen.getByRole("switch", { name: "Live" }));
    expect(calls, Object.keys(own).join()).toEqual([]);
    unmount();
  }
});
