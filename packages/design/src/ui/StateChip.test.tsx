import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { StateChip } from "./StateChip";
import { TooltipsOff } from "./TooltipsOff";

test("a state chip is a button named by its words and its value, and runs its press", () => {
  const press = mock(() => {});
  render(<StateChip label="Failing" onClick={press} value={3} />);
  const chip = screen.getByRole("button", { name: "Failing 3" });
  expect(chip.getAttribute("type")).toBe("button");
  expect(chip.hasAttribute("aria-pressed")).toBe(false);
  fireEvent.click(chip);
  expect(press).toHaveBeenCalledTimes(1);
});

test("a chip that is a choice says whether it is chosen", () => {
  render(
    <>
      <StateChip chosen label="Open" />
      <StateChip chosen={false} label="All" />
    </>
  );
  expect(
    ["Open", "All"].map((name) => screen.getByRole("button", { name }).getAttribute("aria-pressed"))
  ).toEqual(["true", "false"]);
});

test("a held state chip keeps the focus and runs no press", () => {
  const press = mock(() => {});
  render(<StateChip aria-disabled label="3 unread replies" onClick={press} />);
  const chip = screen.getByRole("button", { name: "3 unread replies" });
  chip.focus();
  fireEvent.click(chip);
  expect(document.activeElement).toBe(chip);
  expect(chip.getAttribute("aria-disabled")).toBe("true");
  expect(press).not.toHaveBeenCalled();
});

test("Enter held on a state chip presses it once, after the caller has heard each key", () => {
  const heard: boolean[] = [];
  render(<StateChip label="Draft" onKeyDown={({ repeat }) => heard.push(repeat)} tone="draft" />);
  const chip = screen.getByRole("button", { name: "Draft" });
  expect(fireEvent.keyDown(chip, { key: "Enter" })).toBe(true);
  expect(fireEvent.keyDown(chip, { key: "Enter", repeat: true })).toBe(false);
  expect(heard).toEqual([false, true]);
});

test("a chip that cuts its words shows them whole on hover, unless it wraps, has a title or tooltips are off", () => {
  const chips = (
    <>
      <StateChip label="Owner" value="Nightly release pipeline" />
      <StateChip label="Nightly release pipeline" />
      <StateChip label="Parent" value="Shared build cluster" wrap />
      <StateChip label="Ada" title="Remove Ada from this message" />
    </>
  );
  const titles = () =>
    screen
      .getAllByRole("button")
      .map((chip) =>
        [chip, ...chip.querySelectorAll("[title]")].map((part) => part.getAttribute("title"))
      );
  const { rerender } = render(chips);
  expect(titles()).toEqual([
    [null, "Owner Nightly release pipeline"],
    [null, "Nightly release pipeline"],
    [null],
    ["Remove Ada from this message"],
  ]);
  rerender(<TooltipsOff>{chips}</TooltipsOff>);
  expect(titles()).toEqual([[null], [null], [null], [null]]);
});

test("the sign of a removable chip is not part of its name, and its title is gone where tooltips are off", () => {
  const chip = <StateChip label="Ada" removable title="Remove Ada from this message" />;
  const { rerender } = render(chip);
  const drawn = screen.getByRole("button", { name: "Ada" });
  expect(drawn.querySelector('[data-icon="close"]')?.getAttribute("aria-hidden")).toBe("true");
  expect(drawn.getAttribute("title")).toBe("Remove Ada from this message");
  rerender(<TooltipsOff>{chip}</TooltipsOff>);
  expect(screen.getByRole("button", { name: "Ada" }).hasAttribute("title")).toBe(false);
});
