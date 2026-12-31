import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { Chip } from "./Chip";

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

test("a chip of a field says the name of the field and then its value", () => {
  const press = mock(() => {});
  render(<Chip field="Owner" label="BET and LINUX controllers" onClick={press} />);
  const chip = screen.getByRole("button", { name: "Owner BET and LINUX controllers" });
  expect(chip.getAttribute("aria-pressed")).toBeNull();
  fireEvent.click(chip);
  expect(press).toHaveBeenCalledTimes(1);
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
