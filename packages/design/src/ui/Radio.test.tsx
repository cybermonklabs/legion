import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Radio, RadioGroup } from "./Radio";

// A press on a radio or its label, and the arrow keys, are the browser row's
// (consumer/controls.e2e.ts): happy-dom hands the click Base UI gives its hidden input back to the
// label's control without end.
test("a radio group is named by its label, and each radio by its own", () => {
  const { rerender } = render(
    <RadioGroup label="Urgency" value="low">
      <Radio label="Low" value="low" />
      <Radio label="High" value="high" />
    </RadioGroup>
  );
  expect(screen.getByRole("radiogroup", { name: "Urgency" })).toBeDefined();
  const low = screen.getByRole("radio", { name: "Low" });
  const high = screen.getByRole("radio", { name: "High" });
  expect([low.getAttribute("aria-checked"), high.getAttribute("aria-checked")]).toEqual([
    "true",
    "false",
  ]);
  rerender(
    <RadioGroup label="Urgency" value="high">
      <Radio label="Low" value="low" />
      <Radio label="High" value="high" />
    </RadioGroup>
  );
  expect([low.getAttribute("aria-checked"), high.getAttribute("aria-checked")]).toEqual([
    "false",
    "true",
  ]);
});
