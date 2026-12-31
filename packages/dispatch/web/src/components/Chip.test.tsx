import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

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
