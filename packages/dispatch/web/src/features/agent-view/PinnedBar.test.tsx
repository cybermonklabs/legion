import { afterEach, expect, mock, spyOn, test } from "bun:test";
import type { AgentStreamPlan, AgentStreamSubagent } from "@legion/contracts";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { installResizeObserver } from "../../__tests__/scroll-box";
import { PinnedBar } from "./PinnedBar";

afterEach(cleanup);

const PLAN: AgentStreamPlan = {
  entries: [
    { content: "Read a.txt", status: "completed" },
    { content: "Count its letters", status: "in_progress" },
    { content: "Write the report", status: "pending" },
    { blocker: "Waiting for the hostname", content: "Add the hostname", status: "blocked" },
    { content: "Print the date by hand", status: "abandoned" },
  ],
};

function subagent(id: string, fields: Partial<AgentStreamSubagent> = {}): AgentStreamSubagent {
  return { id, state: "running", title: `The task of ${id}`, toolCallId: "task", ...fields };
}

function Bar({
  loading,
  onSelect = () => {},
  plan,
  subagents,
  subagentsRunningOmitted,
}: {
  loading?: string;
  onSelect?: (subagent: AgentStreamSubagent) => void;
  plan?: AgentStreamPlan;
  subagents?: readonly AgentStreamSubagent[];
  subagentsRunningOmitted?: number;
}) {
  return (
    <PinnedBar
      loading={loading}
      onCloseTranscript={() => {}}
      onSelect={onSelect}
      plan={plan}
      sessionId="session-1"
      subagents={subagents}
      subagentsRunningOmitted={subagentsRunningOmitted}
      transcriptOf={undefined}
    />
  );
}

/** Draws the bar `width` px wide, as the live view it spans is laid out. */
function drawBarAt(width: { current: number }): () => void {
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const wide = this.getAttribute("data-testid") === "agent-pinned-bar" ? width.current : 0;
    return new DOMRect(0, 0, wide, 0);
  });
  return () => spy.mockRestore();
}

test("the bar pins the plan while an entry is pending, in progress or blocked, and drops it once every entry is completed or abandoned", () => {
  const view = render(<Bar plan={PLAN} />);
  expect(screen.getByTestId("agent-pinned-plan")).toHaveTextContent("1 of 4 done");

  const blockedOnly: AgentStreamPlan = {
    entries: [
      { content: "Read a.txt", status: "completed" },
      { blocker: "Waiting for the hostname", content: "Add the hostname", status: "blocked" },
    ],
  };
  view.rerender(<Bar plan={blockedOnly} />);
  expect(screen.getByTestId("agent-pinned-plan")).toHaveTextContent("1 of 2 done");

  const done: AgentStreamPlan = {
    entries: PLAN.entries.map((entry) => ({
      ...entry,
      status: entry.status === "abandoned" ? "abandoned" : "completed",
    })),
  };
  view.rerender(<Bar plan={done} />);
  expect(screen.queryByTestId("agent-pinned-plan")).toBeNull();
  view.rerender(<Bar plan={{ entries: [] }} />);
  expect(screen.queryByTestId("agent-pinned-plan")).toBeNull();
  expect(screen.getByTestId("agent-pinned-bar").childElementCount).toBe(0);
});

test("from 768 px of the view's width the pinned plan reads Current: X · N left, and below it N of M done, the current entry shown once the bar is opened", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const width = { current: 900 };
  const restore = drawBarAt(width);
  try {
    render(<Bar plan={PLAN} />);
    const pinned = screen.getByTestId("agent-pinned-plan");
    expect(pinned).toHaveTextContent("Current: Count its letters · 3 left");

    width.current = 390;
    sizes.resize(screen.getByTestId("agent-pinned-bar"));
    expect(pinned).toHaveTextContent("1 of 4 done");
    expect(pinned).not.toHaveTextContent("Current:");
    expect(pinned).not.toHaveTextContent("Count its letters");

    await user.click(within(pinned).getByRole("button", { expanded: false }));
    expect(within(pinned).getByRole("button", { expanded: true })).toBeTruthy();
    expect(pinned).toHaveTextContent("Current: Count its letters");
    const items = within(pinned).getAllByRole("listitem");
    expect(items.map((item) => item.getAttribute("data-status"))).toEqual(
      PLAN.entries.map((entry) => entry.status)
    );
    expect(items[3]).toHaveTextContent("blocked");
    expect(items[3]).toHaveTextContent("Waiting for the hostname");
  } finally {
    restore();
    sizes.restore();
  }
});

test("the plan's current entry, where none is in progress, is the first blocked one, said so in words", () => {
  const sizes = installResizeObserver();
  const restore = drawBarAt({ current: 1024 });
  try {
    render(
      <Bar
        plan={{
          entries: [
            { content: "Write the report", status: "pending" },
            { content: "Add the hostname", status: "blocked" },
          ],
        }}
      />
    );
    expect(screen.getByTestId("agent-pinned-plan")).toHaveTextContent(
      "Current: Add the hostname (blocked) · 2 left"
    );
  } finally {
    restore();
    sizes.restore();
  }
});

test("one running subagent shows on one line by its title, state and activity, and a finished one leaves the bar", async () => {
  const user = userEvent.setup();
  const onSelect = mock((_: AgentStreamSubagent) => {});
  render(
    <Bar
      onSelect={onSelect}
      subagents={[
        subagent("ChronicPerch", { outcome: "Thu Dec 18", state: "completed" }),
        subagent("DefiniteSparrow", { activity: "Printing hostname" }),
      ]}
    />
  );
  const bar = screen.getByTestId("agent-pinned-subagents");
  const entry = within(bar).getByRole("button");
  expect(entry).toHaveAttribute("data-subagent-id", "DefiniteSparrow");
  expect(entry).toHaveTextContent("The task of DefiniteSparrow");
  expect(entry).toHaveTextContent("running");
  expect(entry).toHaveTextContent("Printing hostname");
  expect(bar).not.toHaveTextContent("ChronicPerch");
  expect(bar).not.toHaveTextContent(/\d+ subagents running/);
  await user.click(entry);
  expect(onSelect.mock.calls.map(([chosen]) => chosen.id)).toEqual(["DefiniteSparrow"]);
});

test("several running subagents show as N subagents running, which opens to the list of them, and the one the view loads turns for says so", async () => {
  const user = userEvent.setup();
  const running = [
    subagent("ChronicPerch", { activity: "Printing current date" }),
    subagent("DefiniteSparrow", { activity: "Printing hostname" }),
    subagent("Reviewer", { activity: "Reading report.md", toolCallId: "claude-task" }),
  ];
  const view = render(<Bar subagents={running} />);
  const bar = screen.getByTestId("agent-pinned-subagents");
  const toggle = within(bar).getByRole("button", { name: "3 subagents running" });
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  expect(bar.querySelectorAll("[data-subagent-id]")).toHaveLength(0);

  await user.click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  const entries = [...bar.querySelectorAll<HTMLElement>("[data-subagent-id]")];
  expect(entries.map((entry) => entry.dataset.subagentId)).toEqual([
    "ChronicPerch",
    "DefiniteSparrow",
    "Reviewer",
  ]);
  expect(entries[2]).toHaveTextContent("Reading report.md");

  view.rerender(<Bar loading="Reviewer" subagents={running} />);
  const loading = bar.querySelector<HTMLElement>('[data-subagent-id="Reviewer"]');
  expect(loading).toHaveAttribute("aria-busy", "true");
  expect(loading).toHaveTextContent("Loading earlier turns…");
  expect(loading).not.toHaveTextContent("Reading report.md");
});

// A frame counts the children it left out that have no recorded end (`runningOmitted`): one left
// out while it ran still runs after every child the frame holds has ended.
test("the bar keeps its subagents while a child the frame left out still runs, after every child it holds has ended", async () => {
  const user = userEvent.setup();
  render(
    <Bar
      subagents={[subagent("ChronicPerch", { state: "completed" })]}
      subagentsRunningOmitted={1}
    />
  );
  const bar = screen.getByTestId("agent-pinned-subagents");
  await user.click(within(bar).getByRole("button", { name: "1 subagent running" }));
  expect(bar.querySelectorAll("[data-subagent-id]")).toHaveLength(0);
  expect(bar).toHaveTextContent("1 more subagent left out");
});
