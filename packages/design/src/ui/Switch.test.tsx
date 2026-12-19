import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Switch } from "./Switch";

// A press on the switch or its label is the browser row's (consumer/controls.e2e.ts): happy-dom
// hands the click Base UI gives its hidden input back to the label's control without end.
test("a switch is named by its label and draws the state it is given", () => {
  const { rerender } = render(<Switch checked label="Live" />);
  const control = screen.getByRole("switch", { name: "Live" });
  expect(control.getAttribute("aria-checked")).toBe("true");
  rerender(<Switch checked={false} label="Live" />);
  expect(control.getAttribute("aria-checked")).toBe("false");
});
