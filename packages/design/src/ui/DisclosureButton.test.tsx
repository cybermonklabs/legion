import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { DisclosureButton } from "./DisclosureButton";
import { PaletteScope } from "./PaletteScope";

test("a disclosure button is a native button of type button that runs its press and says whether its content is open", () => {
  const press = mock(() => {});
  const { rerender } = render(
    <DisclosureButton onClick={press} open={false}>
      Ended tokens (2)
    </DisclosureButton>
  );
  const button = screen.getByRole("button", { name: "Ended tokens (2)" });
  expect(button.getAttribute("type")).toBe("button");
  expect(button.getAttribute("aria-expanded")).toBe("false");
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
  rerender(
    <DisclosureButton onClick={press} open>
      Ended tokens (2)
    </DisclosureButton>
  );
  expect(button.getAttribute("aria-expanded")).toBe("true");
});

test("a disclosure button's triangle stands before its label in the disclosure colour and turns down while its content is open", () => {
  const { rerender } = render(<DisclosureButton open={false}>Ended tokens (2)</DisclosureButton>);
  const button = screen.getByRole("button", { name: "Ended tokens (2)" });
  const triangle = button.firstElementChild;
  expect(triangle?.tagName.toLowerCase()).toBe("svg");
  expect(triangle?.getAttribute("aria-hidden")).toBe("true");
  expect(triangle?.classList.contains("text-text-disabled")).toBe(true);
  expect(triangle?.classList.contains("rotate-90")).toBe(false);
  rerender(<DisclosureButton open>Ended tokens (2)</DisclosureButton>);
  expect(button.firstElementChild?.classList.contains("rotate-90")).toBe(true);
});

test("a dense disclosure button keeps a 44 px press square by touch without a 44 px box", () => {
  render(
    <DisclosureButton dense open={false}>
      Today
    </DisclosureButton>
  );
  const button = screen.getByRole("button", { name: "Today" });
  expect(button.classList.contains("min-h-11")).toBe(false);
  expect(button.classList.contains("min-h-7")).toBe(true);
  expect(button.className).toContain("any-pointer-coarse:before:min-h-11");
});

test("a disclosure button of the inherited tone takes the type and colour of the line it sits in", () => {
  render(
    <h2 className="text-xs text-ink-muted-strong">
      <DisclosureButton open={false} tone="inherit">
        <span className="truncate">Today</span>
      </DisclosureButton>
    </h2>
  );
  const button = screen.getByRole("button", { name: "Today" });
  expect(button.classList.contains("text-sm")).toBe(false);
  expect(button.classList.contains("text-empty-state")).toBe(false);
  expect(button.lastElementChild?.className).toBe("truncate");
});

test("a disclosure button and its triangle carry the palette of the scope around them, and none outside a scope", () => {
  const marks = () => {
    const button = screen.getByRole("button", { name: "Show diff" });
    return [button, button.querySelector("svg")].map((part) => part?.getAttribute("data-palette"));
  };
  const { rerender } = render(<DisclosureButton open={false}>Show diff</DisclosureButton>);
  expect(marks()).toEqual([null, null]);
  rerender(
    <PaletteScope name="page">
      <DisclosureButton open={false}>Show diff</DisclosureButton>
    </PaletteScope>
  );
  expect(marks()).toEqual(["page", "page"]);
});
