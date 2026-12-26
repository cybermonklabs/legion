import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { Checkbox } from "./Checkbox";

test("a checkbox is named by its label and draws the state it is given", () => {
  const { rerender } = render(<Checkbox checked={false} label="Notify" />);
  const box = screen.getByRole("checkbox", { name: "Notify" });
  expect(box.tagName).toBe("BUTTON");
  expect(box.getAttribute("aria-checked")).toBe("false");
  rerender(<Checkbox checked label="Notify" />);
  expect(box.getAttribute("aria-checked")).toBe("true");
});

test("a checkbox drawn at medium weight sets its label at 500, and one drawn plain at 400", () => {
  const { rerender } = render(<Checkbox label="Notify" weight="medium" />);
  const label = screen.getByText("Notify");
  expect(label.classList.contains("font-medium")).toBe(true);
  rerender(<Checkbox label="Notify" />);
  expect(label.classList.contains("font-medium")).toBe(false);
});

test("Ctrl+Enter and Cmd+Enter on a checkbox reach the page around it; Enter alone does not", () => {
  const keys: [string, boolean][] = [];
  render(
    <Checkbox
      label="Notify"
      onKeyDown={(event) => keys.push([event.key, event.baseUIHandlerPrevented === true])}
    />
  );
  const box = screen.getByRole("checkbox", { name: "Notify" });
  expect(fireEvent.keyDown(box, { key: "Enter", ctrlKey: true })).toBe(true);
  expect(fireEvent.keyDown(box, { key: "Enter", metaKey: true })).toBe(true);
  expect(fireEvent.keyDown(box, { key: "Enter" })).toBe(false);
  expect(keys).toEqual([
    ["Enter", true],
    ["Enter", true],
    ["Enter", false],
  ]);
});
