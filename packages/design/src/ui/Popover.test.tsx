import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Popover, PopoverTrigger } from "./Popover";

test("a popover's trigger is a button by default and a round pill with a look of its own while open when asked", () => {
  render(
    <>
      <Popover>
        <PopoverTrigger>Filters</PopoverTrigger>
      </Popover>
      <Popover open>
        <PopoverTrigger shape="pill">To-dos</PopoverTrigger>
      </Popover>
    </>
  );
  const button = screen.getByRole("button", { name: "Filters" });
  expect(button.classList.contains("rounded-md")).toBe(true);
  expect(button.classList.contains("rounded-full")).toBe(false);
  const pill = screen.getByText("To-dos");
  expect(pill.classList.contains("rounded-full")).toBe(true);
  expect(pill.classList.contains("any-pointer-coarse:before:min-h-[min(44px,2.75rem)]")).toBe(true);
  expect(pill.hasAttribute("data-popup-open")).toBe(true);
  expect(pill.classList.contains("data-[popup-open]:border-accent")).toBe(true);
});
