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

test("a checkbox keeps the fuller name its caller gives it beside its label", () => {
  render(<Checkbox aria-label="Approve (new token)" label="Approve" />);
  expect(screen.getByRole("checkbox", { name: "Approve (new token)" })).toBeDefined();
  expect(screen.getByText("Approve").tagName).toBe("LABEL");
});

test("a checkbox with a hidden label draws the box alone, with the label as its name", () => {
  const changes: [boolean, boolean][] = [];
  const { container } = render(
    <Checkbox
      label="Select CORE-1"
      labelHidden
      onCheckedChange={(checked, { event }) =>
        changes.push([checked, event instanceof MouseEvent && event.shiftKey])
      }
    />
  );
  const box = screen.getByRole("checkbox", { name: "Select CORE-1" });
  expect(container.querySelector("label")).toBeNull();
  expect(container.textContent).toBe("");
  expect(box.hasAttribute("data-checkbox-alone")).toBe(true);
  fireEvent.click(box);
  fireEvent.click(box, { shiftKey: true });
  expect(changes).toEqual([
    [true, false],
    [false, true],
  ]);
});

test("a checkbox for a list that is partly chosen is mixed, and a press asks for all of it", () => {
  const changes: boolean[] = [];
  render(
    <Checkbox
      aria-describedby="count"
      checked={false}
      indeterminate
      label="Select all"
      labelHidden
      onCheckedChange={(checked) => changes.push(checked)}
    />
  );
  const box = screen.getByRole("checkbox", { name: "Select all" });
  expect(box.getAttribute("aria-checked")).toBe("mixed");
  expect(box.getAttribute("aria-describedby")).toBe("count");
  expect(box.querySelector("path")?.getAttribute("d")).toBe("M3 8h10");
  fireEvent.click(box);
  expect(changes).toEqual([true]);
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
  fireEvent.keyDown(box, { key: "Enter", ctrlKey: true });
  fireEvent.keyDown(box, { key: "Enter", metaKey: true });
  expect(fireEvent.keyDown(box, { key: "Enter" })).toBe(false);
  expect(keys).toEqual([
    ["Enter", true],
    ["Enter", true],
    ["Enter", false],
  ]);
});
