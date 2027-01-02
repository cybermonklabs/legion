import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { NoTooltips } from "../NoTooltips";
import { type ThreadChoice, ThreadChoices } from "./ThreadChoices";

function Host() {
  const [choice, setChoice] = useState<ThreadChoice>("all");
  return (
    <NoTooltips>
      <ThreadChoices choice={choice} onChoose={setChoice} />
    </NoTooltips>
  );
}

test("the choices above the threads are the shared chips in the page's colours, and one of them is chosen", async () => {
  const user = userEvent.setup();
  render(<Host />);
  const chips = screen.getAllByRole("button");
  const pressed = () => chips.map((chip) => chip.getAttribute("aria-pressed"));
  expect(chips.map((chip) => chip.textContent)).toEqual([
    "Mine",
    "Waiting on you",
    "All",
    "Agents",
  ]);
  expect(pressed()).toEqual(["false", "false", "true", "false"]);
  for (const chip of chips) {
    expect(chip).toHaveAttribute("data-design-focus");
    expect(chip).toHaveAttribute("data-palette", "page");
    expect(chip).not.toHaveAttribute("title");
  }
  await user.click(screen.getByRole("button", { name: "Mine" }));
  expect(pressed()).toEqual(["true", "false", "false", "false"]);
});
