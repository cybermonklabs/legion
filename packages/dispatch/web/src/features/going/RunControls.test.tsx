import { expect, test } from "bun:test";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { type ApprovalMode, levelWords, RunControls, type RunLevel } from "./RunControls";

function Host({ levels, modes }: { readonly levels: RunLevel[]; readonly modes: ApprovalMode[] }) {
  const [level, setLevel] = useState<RunLevel>("standard");
  const [mode, setMode] = useState<ApprovalMode>("ask");
  return (
    <RunControls
      controls={{
        level,
        mode,
        setLevel: (next) => {
          levels.push(next);
          setLevel(next);
        },
        setMode: (next) => {
          modes.push(next);
          setMode(next);
        },
      }}
    />
  );
}

function shownWords(): string | null {
  return screen.getByTestId("run-level-words").textContent;
}

test("each level names its model calls and its effort, and no time limit", () => {
  expect(levelWords("fast")).toBe("Fast: up to 6 model calls, low reasoning effort.");
  expect(levelWords("standard")).toBe("Standard: up to 24 model calls, medium reasoning effort.");
  expect(levelWords("deep")).toBe("Deep: up to 80 model calls, high reasoning effort.");
});

test("the level control starts at Standard and a pressed level becomes the run's level", async () => {
  const user = userEvent.setup();
  const levels: RunLevel[] = [];
  const view = render(<Host levels={levels} modes={[]} />);
  try {
    const control = within(screen.getByRole("group", { name: "Level" }));
    expect(control.getByRole("button", { name: "Standard" }).getAttribute("aria-pressed")).toBe(
      "true"
    );
    expect(shownWords()).toBe(levelWords("standard"));
    await user.click(control.getByRole("button", { name: "Deep" }));
    expect(levels).toEqual(["deep"]);
    expect(control.getByRole("button", { name: "Deep" }).getAttribute("aria-pressed")).toBe("true");
    expect(control.getByRole("button", { name: "Standard" }).getAttribute("aria-pressed")).toBe(
      "false"
    );
    expect(shownWords()).toBe(levelWords("deep"));
    await user.click(control.getByRole("button", { name: "Fast" }));
    expect(levels).toEqual(["deep", "fast"]);
    expect(shownWords()).toBe(levelWords("fast"));
  } finally {
    view.unmount();
  }
});

test("the Approvals menu explains both modes and what waits in each, and Auto-review can be chosen", async () => {
  const user = userEvent.setup();
  const modes: ApprovalMode[] = [];
  const view = render(<Host levels={[]} modes={modes} />);
  try {
    const trigger = screen.getByRole("button", { name: /Approvals/u });
    expect(trigger.textContent?.trim()).toBe("Approvals: Ask");
    expect(trigger.querySelector('svg[data-icon="chevron-down"]')).not.toBeNull();
    await user.click(trigger);
    const group = within(
      screen.getByRole("radiogroup", { name: "Approvals for this conversation" })
    );
    const ask = group.getByRole("radio", { name: /^Ask/u });
    const auto = group.getByRole("radio", { name: /^Auto-review/u });
    expect(ask).toBeChecked();
    expect(auto).not.toBeChecked();
    const menu = screen.getByRole("dialog", { name: "Approvals for this conversation" });
    expect(menu.textContent).toContain("Every plan waits for you to approve it.");
    expect(menu.textContent).toContain(
      "A review model reads your words and the plan, never what the tools read."
    );
    const waits = screen.getByTestId("run-mode-waits");
    expect(waits.textContent).toContain("Waits in both modes");
    expect(waits.textContent).toContain("A change to Dispatch's settings.");
    expect(waits.textContent).toContain("Also waits in Auto-review");
    expect(waits.textContent).toContain("Any change that writes text that others read.");
    expect(waits.textContent).toContain("Reads never wait.");
    await user.click(auto);
    expect(modes).toEqual(["auto_review"]);
    expect(screen.getByRole("button", { name: /Approvals/u }).textContent).toContain(
      "Approvals: Auto-review"
    );
  } finally {
    view.unmount();
  }
});
