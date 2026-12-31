import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { PaletteScope } from "./PaletteScope";
import { SortButton } from "./SortButton";
import { TooltipsOff } from "./TooltipsOff";

test("a sort button draws the arrow of its direction after its words, or before them at the end of a column", () => {
  const { rerender } = render(<SortButton sorted={undefined}>Minutes</SortButton>);
  const button = screen.getByRole("button");
  expect(button.textContent).toBe("Minutes");
  rerender(<SortButton sorted="ascending">Minutes</SortButton>);
  expect(button.textContent).toBe("Minutes▲");
  rerender(
    <SortButton align="end" sorted="descending">
      Minutes
    </SortButton>
  );
  expect(button.textContent).toBe("▼Minutes");
});

test("a sort button hands on a press with its shift key, and a drag", () => {
  const press = mock((shift: boolean) => shift);
  const drag = mock(() => {});
  render(
    <SortButton
      draggable
      onClick={(event) => press(event.shiftKey)}
      onDragStart={drag}
      sorted={undefined}
    >
      Minutes
    </SortButton>
  );
  const button = screen.getByRole("button", { name: "Minutes" });
  fireEvent.click(button, { shiftKey: true });
  expect(press).toHaveBeenCalledWith(true);
  expect(button.getAttribute("draggable")).toBe("true");
  fireEvent.dragStart(button);
  expect(drag).toHaveBeenCalledTimes(1);
});

test("a sort button and its arrow carry the palette of their place, with a tooltip only where a page has them", () => {
  const button = (
    <SortButton sorted="ascending" title="Sort by Minutes">
      Minutes
    </SortButton>
  );
  const { rerender } = render(button);
  expect(screen.getByRole("button").title).toBe("Sort by Minutes");
  expect(screen.getByRole("button").hasAttribute("data-palette")).toBe(false);
  expect(screen.getByText("▲").hasAttribute("data-palette")).toBe(false);
  rerender(
    <TooltipsOff>
      <PaletteScope name="page">{button}</PaletteScope>
    </TooltipsOff>
  );
  expect(screen.getByRole("button").hasAttribute("title")).toBe(false);
  expect(screen.getByRole("button").getAttribute("data-palette")).toBe("page");
  expect(screen.getByText("▲").getAttribute("data-palette")).toBe("page");
});
