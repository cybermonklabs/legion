import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { ChoiceChips } from "./ChoiceChips";
import { PaletteScope } from "./PaletteScope";

const CHOICES = [
  { label: "All", marks: { "data-choice": "all" }, value: "all" },
  { count: { marks: { "data-count": "" }, value: "2" }, label: "Failing", value: "failing" },
  { label: "Passing", value: "passing" },
] as const;

const pressed = () =>
  screen
    .getAllByRole("button")
    .map((chip) => [chip.textContent, chip.getAttribute("aria-pressed")]);

test("one chip of a named group is pressed, and a press names its choice", () => {
  const choose = mock(() => {});
  const row = (value: "all" | "failing") => (
    <ChoiceChips choices={CHOICES} label="View" onChange={choose} value={value} />
  );
  const { rerender } = render(row("all"));
  const group = within(screen.getByRole("group", { name: "View" }));
  expect(pressed()).toEqual([
    ["All", "true"],
    ["Failing 2", "false"],
    ["Passing", "false"],
  ]);
  fireEvent.click(group.getByRole("button", { name: "Failing 2" }));
  fireEvent.click(group.getByRole("button", { name: "All" }));
  expect(choose.mock.calls as unknown[]).toEqual([["failing"], ["all"]]);
  rerender(row("failing"));
  expect(pressed()).toEqual([
    ["All", "false"],
    ["Failing 2", "true"],
    ["Passing", "false"],
  ]);
});

test("a row without a name is no group, and it, a choice and a count keep the marks a page gives them", () => {
  const { container } = render(
    <PaletteScope name="page">
      <ChoiceChips choices={CHOICES} data-row="" onChange={() => {}} value="all" />
    </PaletteScope>
  );
  expect(screen.queryByRole("group")).toBeNull();
  expect(container.querySelectorAll("[data-row] > button[data-palette=page]")).toHaveLength(3);
  expect(container.querySelector("[data-choice=all]")?.textContent).toBe("All");
  expect(container.querySelector("[data-count]")?.textContent).toBe("2");
});
