import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Button } from "./Button";
import { IconButton } from "./IconButton";
import { Tooltip } from "./Tooltip";
import { TooltipsOff } from "./TooltipsOff";

test("a closed tooltip draws its trigger with no popup and no description", () => {
  render(
    <Tooltip label="Order by priority">
      <Button>Order</Button>
    </Tooltip>
  );
  const trigger = screen.getByRole("button", { name: "Order" });
  expect(trigger.hasAttribute("aria-describedby")).toBe(false);
  expect(screen.queryByRole("tooltip")).toBeNull();
});

test("inside TooltipsOff a trigger with no aria-label takes the label as its name", () => {
  render(
    <TooltipsOff>
      <Tooltip label="Order by priority" shortcut="O">
        <Button>Order</Button>
      </Tooltip>
    </TooltipsOff>
  );
  expect(screen.getByRole("button", { name: "Order by priority" })).toBeDefined();
  expect(screen.queryByRole("tooltip")).toBeNull();
});

test("TooltipsOff with off={false} leaves the tooltips on, and what stands in it stays mounted through the change", () => {
  const drawn = (off: boolean) => (
    <TooltipsOff off={off}>
      <Button title="The whole reason">Order</Button>
    </TooltipsOff>
  );
  const { rerender } = render(drawn(false));
  const button = screen.getByRole("button", { name: "Order" });
  expect(button.getAttribute("title")).toBe("The whole reason");
  rerender(drawn(true));
  expect(screen.getByRole("button", { name: "Order" })).toBe(button);
  expect(button.hasAttribute("title")).toBe(false);
});

test("inside TooltipsOff a trigger keeps the name it gives itself", () => {
  render(
    <TooltipsOff>
      <Tooltip label="Assign to someone">
        <Button aria-label="Assign">Assign</Button>
      </Tooltip>
      <Tooltip label="Assign to someone" shortcut="A">
        <IconButton icon="assign" label="Assign" />
      </Tooltip>
    </TooltipsOff>
  );
  expect(screen.getAllByRole("button", { name: "Assign" })).toHaveLength(2);
});
