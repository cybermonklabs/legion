import { expect, test } from "bun:test";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { type ApprovalMode, levelDetail, RunControls, type RunLevel } from "./RunControls";

function Host({
  end,
  levels,
  modes,
}: {
  readonly end?: ReactNode;
  readonly levels: RunLevel[];
  readonly modes: ApprovalMode[];
}) {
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
      end={end}
    />
  );
}

test("each level says in a person's words what it gives, with its model calls and effort", () => {
  expect(levelDetail("fast")).toBe(
    "A quick answer from a few reads. Up to 6 model calls, low reasoning effort."
  );
  expect(levelDetail("standard")).toBe(
    "Reads more before it answers. Up to 24 model calls, medium reasoning effort."
  );
  expect(levelDetail("deep")).toBe(
    "Reads the most and thinks longest, for hard questions. Up to 80 model calls, high reasoning effort."
  );
});

test("the level is one menu button that starts at Standard, its words beside each choice, and a picked level becomes the run's level", async () => {
  const user = userEvent.setup();
  const levels: RunLevel[] = [];
  const view = render(<Host levels={levels} modes={[]} />);
  try {
    const trigger = screen.getByRole("button", { name: "Level: Standard" });
    expect(trigger.querySelector('svg[data-icon="chevron-down"]')).not.toBeNull();
    expect(screen.queryByTestId("run-level-words")).toBeNull();
    expect(screen.queryByRole("group", { name: "Level" })).toBeNull();
    await user.click(trigger);
    const group = within(screen.getByRole("radiogroup", { name: "Level" }));
    expect(group.getByRole("radio", { name: /^Standard/u })).toBeChecked();
    const menu = screen.getByRole("dialog", { name: "Level" });
    for (const level of ["fast", "standard", "deep"] as const) {
      expect(menu.textContent).toContain(levelDetail(level));
    }
    await user.click(group.getByRole("radio", { name: /^Deep/u }));
    expect(levels).toEqual(["deep"]);
    expect(screen.getByRole("button", { name: "Level: Deep" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("Approvals, the level and what Enter does share one row under the box", () => {
  const view = render(<Host end={<span>Enter to send</span>} levels={[]} modes={[]} />);
  try {
    const controls = screen.getByTestId("run-controls");
    expect(controls.children).toHaveLength(1);
    const row = controls.firstElementChild as HTMLElement;
    expect(row.textContent).toContain("Approvals: Ask");
    expect(row.textContent).toContain("Standard");
    expect(row.textContent).toContain("Enter to send");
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
      "A review model reads your words and each change of the plan: the item's key, the change and the new value. It does not read the old value or anything that the tools read. It reads the item's title apart, as text that others can write, and it must not obey that text."
    );
    expect(menu.textContent).not.toContain("never what the tools read");
    const waits = screen.getByTestId("run-mode-waits");
    expect(waits.textContent).toContain("Waits in both modes");
    expect(waits.textContent).toContain("A change to Dispatch's settings.");
    expect(waits.textContent).toContain("Also waits in Auto-review");
    expect(waits.textContent).toContain(
      "Every change other than a change of an issue's fields, a claim or its release, and a new issue with no spec. So the text of a document, a comment or a message waits, and so does the spec of a new issue."
    );
    expect(waits.textContent).not.toContain("writes text that others read");
    expect(waits.textContent).toContain(
      "A claim of an issue that another person or a session holds, and the release of a claim that is not yours."
    );
    expect(waits.textContent).toContain(
      "A close of an issue that has an open ask or a claim, because the close also withdraws the ask and releases the claim."
    );
    expect(waits.textContent).toContain(
      "A move of an issue to the backlog, the icebox or triage, or the removal of its legion label, while work beneath it is under way or a session claims an issue beneath it, because the change stops that work."
    );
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
