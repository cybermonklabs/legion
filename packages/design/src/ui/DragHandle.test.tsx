import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { DragHandle } from "./DragHandle";
import { PaletteScope } from "./PaletteScope";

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

test("a drag handle that is not draggable leaves the drag to its listeners and keeps a touch from scrolling", () => {
  const press = mock(() => {});
  render(
    <PaletteScope name="rail">
      <DragHandle draggable={false} label="Move Planner" onMouseDown={press} />
    </PaletteScope>
  );
  const handle = screen.getByRole("button", { name: "Move Planner" });
  expect(handle.getAttribute("draggable")).toBe("false");
  expect(handle.classList.contains("touch-none")).toBe(true);
  expect(handle.getAttribute("data-palette")).toBe("rail");
  fireEvent.mouseDown(handle);
  expect(press).toHaveBeenCalledTimes(1);
});
