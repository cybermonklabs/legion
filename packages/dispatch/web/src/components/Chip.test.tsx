import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { NoTooltips } from "../features/issue-page/NoTooltips";
import { Chip } from "./Chip";

test("a chip presses and says whether it is selected", async () => {
  const user = userEvent.setup();
  const presses: number[] = [];
  const view = render(
    <Chip onClick={() => presses.push(1)} selected>
      docs
    </Chip>
  );
  try {
    const chip = screen.getByRole("button", { name: "docs" });
    expect(chip).toHaveAttribute("aria-pressed", "true");
    await user.click(chip);
    expect(presses).toEqual([1]);
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("a chip removed by its words is named by them, draws a cross, and says what a press removes with and without tooltips", async () => {
  const user = userEvent.setup();
  const presses: number[] = [];
  const chip = (
    <Chip
      onClick={() => presses.push(1)}
      removable={{ title: "Remove Planner from this broadcast" }}
      size="narrow-or-short"
      title="Planner"
    >
      Planner
    </Chip>
  );
  const outside = render(chip);
  try {
    const button = screen.getByRole("button", { name: "Planner" });
    expect(button.textContent).toBe("Planner");
    expect(button.querySelector('svg[data-icon="close"]')?.getAttribute("aria-hidden")).toBe(
      "true"
    );
    expect(button).toHaveAttribute("title", "Remove Planner from this broadcast");
    expect(button).toHaveAccessibleDescription("Remove Planner from this broadcast");
    expect(button.querySelector("[title]")).toHaveAttribute("title", "Planner");
    await user.click(button);
    expect(presses).toEqual([1]);
  } finally {
    outside.unmount();
  }
  const inside = render(<NoTooltips>{chip}</NoTooltips>);
  try {
    const button = screen.getByRole("button", { name: "Planner" });
    expect(button.querySelector("[title]")).toBeNull();
    expect(button).not.toHaveAttribute("title");
    expect(button).toHaveAccessibleDescription("Remove Planner from this broadcast");
  } finally {
    inside.unmount();
  }
});
