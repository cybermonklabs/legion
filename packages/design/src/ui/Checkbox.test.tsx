import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Checkbox } from "./Checkbox";

// A press on the mark or its label is the browser row's (consumer/controls.e2e.ts): happy-dom hands
// the click Base UI gives its hidden input back to the label's control without end.
test("a checkbox is named by its label and draws the state it is given", () => {
  const { rerender } = render(<Checkbox checked={false} label="Notify" />);
  const box = screen.getByRole("checkbox", { name: "Notify" });
  expect(box.tagName).toBe("BUTTON");
  expect(box.getAttribute("aria-checked")).toBe("false");
  rerender(<Checkbox checked label="Notify" />);
  expect(box.getAttribute("aria-checked")).toBe("true");
});
