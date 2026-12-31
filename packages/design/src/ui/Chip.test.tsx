import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { Chip } from "./Chip";
import { PaletteScope } from "./PaletteScope";
import { TooltipsOff } from "./TooltipsOff";

test("a chip says whether it is selected, and a chip that is no choice says nothing of it", () => {
  const press = mock(() => {});
  const { rerender } = render(<Chip label="Unread" onClick={press} selected={false} />);
  const chip = screen.getByRole("button", { name: "Unread", pressed: false });
  fireEvent.click(chip);
  expect(press).toHaveBeenCalledTimes(1);
  rerender(<Chip label="Unread" selected />);
  expect(chip.getAttribute("aria-pressed")).toBe("true");
  rerender(<Chip label="Unread" />);
  expect(chip.getAttribute("aria-pressed")).toBeNull();
});

test("a removable chip keeps its mark out of its name and its whole text on its label", () => {
  render(<Chip label="Type: Question" removable title="Type: Question, Approval" />);
  const chip = screen.getByRole("button", { name: "Type: Question" });
  expect(chip.textContent).toBe("Type: Question×");
  expect(screen.getByTitle("Type: Question, Approval").textContent).toBe("Type: Question");
});

test("a value stands beside the label of a chip and is part of its name", () => {
  render(
    <Chip label="Failing" selected={false} size="page" value={<span data-count="">{0}</span>} />
  );
  const chip = screen.getByRole("button", { name: "Failing 0" });
  expect(chip.querySelector("[data-count]")?.textContent).toBe("0");
});

test("a chip that is no choice states its value, and one that wraps keeps its label whole", () => {
  render(<Chip label="Owner" size="page" value="Nightly release pipeline" wrap />);
  const chip = screen.getByRole("button", { name: "Owner Nightly release pipeline" });
  expect(chip.hasAttribute("aria-pressed")).toBe(false);
  expect([...chip.children].map((part) => part.textContent)).toEqual([
    "Owner",
    "Nightly release pipeline",
  ]);
});

test("a chip takes the palette and the tooltips of the page around it", () => {
  const chip = <Chip label="Mine" selected={false} size="page" title="Threads that you wrote in" />;
  const { rerender } = render(<PaletteScope name="page">{chip}</PaletteScope>);
  const drawn = () => screen.getByRole("button", { name: "Mine" });
  expect(drawn().getAttribute("data-palette")).toBe("page");
  expect(screen.getByTitle("Threads that you wrote in").textContent).toBe("Mine");
  rerender(<TooltipsOff>{chip}</TooltipsOff>);
  expect(drawn().hasAttribute("data-palette")).toBe(false);
  expect(screen.queryByTitle("Threads that you wrote in")).toBeNull();
});

test("a chip that a press takes away says so, with and without tooltips, and draws its cross as a shape", () => {
  const chip = (
    <Chip
      label="Planner"
      removable={{ title: "Remove Planner from this broadcast" }}
      size="page"
      title="Planner"
      tone="muted"
    />
  );
  const { rerender } = render(chip);
  const drawn = () => screen.getByRole("button", { name: "Planner" });
  expect(drawn().textContent).toBe("Planner");
  expect(drawn().querySelector('[data-icon="close"]')?.getAttribute("aria-hidden")).toBe("true");
  expect(drawn().getAttribute("title")).toBe("Remove Planner from this broadcast");
  expect(drawn().getAttribute("aria-description")).toBe("Remove Planner from this broadcast");
  rerender(<TooltipsOff>{chip}</TooltipsOff>);
  expect(drawn().hasAttribute("title")).toBe(false);
  expect(drawn().getAttribute("aria-description")).toBe("Remove Planner from this broadcast");
});

test("a held chip stays reachable, sends no press, and passes its caller's attributes on", () => {
  const press = mock(() => {});
  render(
    <Chip
      aria-disabled
      aria-expanded={false}
      data-kind="question"
      label="Question"
      onClick={press}
    />
  );
  const chip = screen.getByRole("button", { name: "Question", expanded: false });
  expect(chip.getAttribute("aria-disabled")).toBe("true");
  expect(chip.hasAttribute("disabled")).toBe(false);
  expect(chip.getAttribute("data-kind")).toBe("question");
  fireEvent.click(chip);
  expect(press).not.toHaveBeenCalled();
});

// If this test fails because it is brittle, delete it.
test("a selected chip takes the look of its tone, and one at rest takes none", () => {
  const { rerender } = render(<Chip label="Urgent" tone="danger" />);
  const chip = screen.getByRole("button", { name: "Urgent" });
  expect(chip.className).toContain("text-ink-muted-strong");
  rerender(<Chip label="Urgent" selected tone="danger" />);
  expect(chip.className).toContain("bg-badge-danger-raised");
  rerender(<Chip label="Urgent" selected />);
  expect(chip.className).toContain("bg-surface-muted-strong");
});
