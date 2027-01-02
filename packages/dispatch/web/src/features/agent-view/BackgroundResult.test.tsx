import { expect, test } from "bun:test";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { renderWithQueries } from "../../__tests__/query-provider";
import { BackgroundResult } from "./BackgroundResult";

test("background results fold behind the shared disclosure, which every job of the row names", async () => {
  renderWithQueries(
    <MemoryRouter>
      <BackgroundResult
        body="build output"
        jobs={[
          { jobId: "bg_1", status: "completed", toolName: "bash" },
          { jobId: "bg_2", status: "failed", toolName: "bash" },
        ]}
        source="Oh My Pi async delivery:"
      />
    </MemoryRouter>
  );
  const toggle = screen.getByRole("button", { expanded: false, name: /bg_1.*bg_2/ });
  const body = document.getElementById(toggle.getAttribute("aria-controls") ?? "");
  expect(toggle).toHaveAttribute("data-design-focus", "");
  expect(toggle.firstElementChild?.tagName.toLowerCase()).toBe("svg");
  expect(within(toggle).getAllByTestId("agent-background-job-summary")).toHaveLength(2);
  expect(body).not.toBeVisible();
  await userEvent.setup().click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  expect(body).toBeVisible();
});
