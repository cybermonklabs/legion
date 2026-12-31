import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { DragHandle } from "./DragHandle";

test("a drag handle is a native button that can be dragged, shows its place beside the grip and is named by its label", () => {
  const drag = mock(() => {});
  render(
    <DragHandle label="Move #2 Telescope" onDragStart={drag}>
      #2
    </DragHandle>
  );
  const handle = screen.getByRole("button", { name: "Move #2 Telescope" });
  expect(handle.getAttribute("type")).toBe("button");
  expect(handle.getAttribute("draggable")).toBe("true");
  expect(handle.textContent).toBe("#2");
  expect(handle.querySelector("svg")?.getAttribute("aria-hidden")).toBe("true");
  fireEvent.dragStart(handle);
  expect(drag).toHaveBeenCalledTimes(1);
});

test("a drag handle without a place draws the grip alone", () => {
  render(<DragHandle label="Move the column" />);
  const handle = screen.getByRole("button", { name: "Move the column" });
  expect(handle.childElementCount).toBe(1);
  expect(handle.firstElementChild?.tagName.toLowerCase()).toBe("svg");
});
