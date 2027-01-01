import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { PaletteScope } from "./PaletteScope";
import { ToolbarButton, ToolbarGlyph } from "./ToolbarButton";
import { TooltipsOff } from "./TooltipsOff";

test("a toolbar button says its label and a count above zero, with its glyph out of the name", () => {
  const press = mock(() => {});
  const { rerender } = render(
    <ToolbarButton count={2} glyph={{ text: "+" }} label="Filter" onClick={press} />
  );
  const button = screen.getByRole("button", { name: "Filter · 2" });
  expect(button.textContent).toBe("+Filter · 2");
  expect(button.getAttribute("aria-label")).toBeNull();
  expect(button.getAttribute("title")).toBeNull();
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
  rerender(<ToolbarButton count={0} label="Filter" />);
  expect(screen.getByRole("button", { name: "Filter" }).textContent).toBe("Filter");
});

test("a button of only a glyph keeps its words as its name and title, and draws its count", () => {
  const { rerender } = render(<ToolbarButton count={3} glyph="funnel" glyphOnly label="Filter" />);
  const button = screen.getByRole("button", { name: "Filter · 3" });
  expect(button.getAttribute("title")).toBe("Filter · 3");
  expect(button.textContent).toBe("3");
  expect(button.querySelector("svg")?.getAttribute("data-icon")).toBe("funnel");
  rerender(<ToolbarButton count={100} glyph="funnel" glyphOnly label="Filter" />);
  expect(button.getAttribute("aria-label")).toBe("Filter · 100");
  expect(button.textContent).toBe("99+");
  rerender(
    <ToolbarButton glyph="funnel" glyphOnly label="Filter" title="Only the owner filters" />
  );
  expect(button.getAttribute("aria-label")).toBe("Filter");
  expect(button.getAttribute("title")).toBe("Only the owner filters");
  expect(button.textContent).toBe("");
});

test("a button that is to show only its glyph and has none shows its words", () => {
  render(<ToolbarButton glyphOnly label="Done" />);
  expect(screen.getByRole("button", { name: "Done" }).textContent).toBe("Done");
});

test("a trailing glyph stands after the words and out of the name, and not on a glyph alone", () => {
  const { rerender } = render(<ToolbarButton label="View" trailingGlyph="chevron-down" />);
  const button = screen.getByRole("button", { name: "View" });
  expect(button.textContent).toBe("View");
  expect(button.lastElementChild?.getAttribute("data-icon")).toBe("chevron-down");
  expect(button.lastElementChild?.getAttribute("aria-hidden")).toBe("true");
  rerender(<ToolbarButton glyph="sliders" glyphOnly label="View" trailingGlyph="chevron-down" />);
  expect(button.querySelector('[data-icon="chevron-down"]')).toBeNull();
  expect(button.querySelector("svg")?.getAttribute("data-icon")).toBe("sliders");
});

test("a caller's own name stands before the label", () => {
  render(<ToolbarButton aria-label="Columns shown" label="Columns" />);
  const button = screen.getByRole("button", { name: "Columns shown" });
  expect(button.textContent).toBe("Columns");
  expect(button.getAttribute("title")).toBe("Columns shown");
});

test("a held toolbar button stays reachable and hands each press to its caller", () => {
  const press = mock(() => {});
  render(<ToolbarButton aria-disabled aria-expanded label="Filter" onClick={press} />);
  const button = screen.getByRole("button", { name: "Filter", expanded: true });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  expect(button.hasAttribute("disabled")).toBe(false);
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
});

test("a caller's key handler reads a held Enter before the button stops its press", () => {
  const stopped: boolean[] = [];
  render(
    <ToolbarButton label="Filter" onKeyDown={(event) => stopped.push(event.defaultPrevented)} />
  );
  const button = screen.getByRole("button", { name: "Filter" });
  expect(fireEvent.keyDown(button, { key: "Enter" })).toBe(true);
  expect(fireEvent.keyDown(button, { key: "Enter", repeat: true })).toBe(false);
  expect(stopped).toEqual([false, false]);
});

test("a word with its count is one hidden text, drawn the same while the count is unknown", () => {
  const { container, rerender } = render(<ToolbarGlyph glyph={{ count: 3, words: "You" }} />);
  const glyph = container.firstElementChild;
  expect(glyph?.textContent).toBe("You 3");
  expect(glyph?.getAttribute("aria-hidden")).toBe("true");
  expect(glyph?.className).toBe("text-xs tabular-nums");
  rerender(<ToolbarGlyph glyph={{ count: undefined, words: "You" }} />);
  expect(container.firstElementChild?.textContent).toBe("You");
  expect(container.firstElementChild?.className).toBe("text-xs tabular-nums");
  rerender(<ToolbarGlyph glyph={undefined} />);
  expect(container.childNodes.length).toBe(0);
});

test("a toolbar button is a press button unless its caller asks for a submit", () => {
  const { rerender } = render(<ToolbarButton label="Filter" />);
  const button = screen.getByRole("button", { name: "Filter" });
  expect(button.getAttribute("type")).toBe("button");
  rerender(<ToolbarButton label="Filter" type="submit" />);
  expect(button.getAttribute("type")).toBe("submit");
});

test("a toolbar button takes the palette of its surroundings", () => {
  const { rerender } = render(
    <PaletteScope name="page">
      <ToolbarButton label="Filter" />
    </PaletteScope>
  );
  const drawn = () => screen.getByRole("button", { name: "Filter" });
  expect(drawn().getAttribute("data-palette")).toBe("page");
  rerender(<ToolbarButton label="Filter" />);
  expect(drawn().hasAttribute("data-palette")).toBe(false);
});

test("inside TooltipsOff a toolbar button carries no title of its own", () => {
  const drawn = <ToolbarButton glyph="funnel" glyphOnly label="Filter" title="Owner filters" />;
  const { rerender } = render(drawn);
  const title = () => screen.getByRole("button", { name: "Filter" }).getAttribute("title");
  expect(title()).toBe("Owner filters");
  rerender(<TooltipsOff>{drawn}</TooltipsOff>);
  expect(title()).toBeNull();
});
