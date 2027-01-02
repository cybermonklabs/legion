import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { GroupHeading } from "./ui/GroupHeading";

test("an agent group is folded by the shared disclosure, with its triangle before the name and the count", async () => {
  let presses = 0;
  const heading = (expanded: boolean, counted: boolean) => (
    <GroupHeading
      agents={[]}
      counted={counted}
      expanded={expanded}
      group="idle"
      onToggle={() => (presses += 1)}
      selected={new Set()}
    />
  );
  const { rerender } = render(heading(false, true));
  const toggle = screen.getByRole("button", { expanded: false });
  expect(toggle).toBe(screen.getByTestId("agents-group-toggle-idle"));
  expect(toggle).toHaveAttribute("data-design-focus", "");
  expect(toggle.firstElementChild?.tagName.toLowerCase()).toBe("svg");
  expect(screen.getByTestId("agents-group-name-idle").textContent).toBe("Idle");
  expect(screen.getByTestId("agents-group-count-idle").textContent).toBe("(0)");
  await userEvent.setup().click(toggle);
  expect(presses).toBe(1);
  rerender(heading(true, false));
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  expect(screen.queryByTestId("agents-group-count-idle")).toBeNull();
});
