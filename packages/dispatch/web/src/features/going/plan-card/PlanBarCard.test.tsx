import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { realClock } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { openBar, planSeen } from "./plan-bar-fixture";
import { changePlan, planRow } from "./plan-fixture";
import { resetKeptRun } from "./run-store";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  resetKeptRun();
});

function plan(): HTMLElement {
  return screen.getByRole("region", { name: "Plan" });
}

function header(): HTMLElement {
  const found = plan().querySelector<HTMLElement>("header");
  if (found === null) throw new Error("the plan has no header");
  return found;
}

test("a waiting plan's header is a sentence of its rows with the server's summary under it, and names the approval mode with a way to its setting", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    expect(header().querySelector("[data-plan-title]")?.textContent).toBe(
      "File 1 issue and change DEMO-15"
    );
    expect(header().textContent).not.toContain("3 changes on 2 issues");
    expect(plan().querySelector("[data-plan-summary]")?.textContent).toBe(
      "The plan sets the priority."
    );
    const mode = within(header()).getByRole("button", { name: "Approval: Ask" });
    await bar.user.click(mode);
    expect(
      screen.getByRole("radiogroup", { name: "Approvals for this conversation" })
    ).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("a plan made in Auto-review says so, and a summary that only repeats the title is not shown twice", async () => {
  const bar = openBar();
  try {
    await planSeen(
      bar,
      changePlan([planRow(0)], { mode: "auto_review", summary: "Change DEMO-15" })
    );
    expect(header().querySelector("[data-plan-title]")?.textContent).toBe("Change DEMO-15");
    expect(within(header()).getByRole("button", { name: "Approval: Auto-review" })).toBeTruthy();
    expect(plan().querySelector("[data-plan-summary]")).toBeNull();
  } finally {
    bar.restore();
  }
});
