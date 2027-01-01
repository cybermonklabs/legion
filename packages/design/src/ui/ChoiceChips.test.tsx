import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { ChoiceChips } from "./ChoiceChips";
import { PaletteScope } from "./PaletteScope";

const CHOICES = [
  { label: "All", marks: { "data-choice": "all" }, value: "all" },
  { label: "Failing", value: "failing" },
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
    ["Failing", "false"],
    ["Passing", "false"],
  ]);
  fireEvent.click(group.getByRole("button", { name: "Failing" }));
  fireEvent.click(group.getByRole("button", { name: "All" }));
  expect(choose.mock.calls as unknown[]).toEqual([["failing"], ["all"]]);
  rerender(row("failing"));
  expect(pressed()).toEqual([
    ["All", "false"],
    ["Failing", "true"],
    ["Passing", "false"],
  ]);
});

test("a row without a name is no group, and it and a choice keep the marks a page gives them", () => {
  const { container } = render(
    <PaletteScope name="page">
      <ChoiceChips choices={CHOICES} marks={{ "data-row": "" }} onChange={() => {}} value="all" />
    </PaletteScope>
  );
  expect(screen.queryByRole("group")).toBeNull();
  expect(container.querySelectorAll("[data-row] > button[data-palette=page]")).toHaveLength(3);
  expect(container.querySelector("[data-choice=all]")?.textContent).toBe("All");
});

test("a choice with the danger tone is red while it is chosen, and has the look of the others while it is not", () => {
  const row = (value: "all" | "failing") => (
    <ChoiceChips
      choices={[CHOICES[0], { ...CHOICES[1], tone: "danger" }, CHOICES[2]]}
      onChange={() => {}}
      value={value}
    />
  );
  const face = (name: string) => screen.getByRole("button", { name }).className;
  const { rerender } = render(row("all"));
  expect(face("Failing")).toBe(face("Passing"));
  const chosen = face("All");
  rerender(row("failing"));
  expect(face("Failing")).toContain("bg-badge-danger-raised");
  expect(new Set([chosen, face("Passing"), face("Failing")]).size).toBe(3);
});
