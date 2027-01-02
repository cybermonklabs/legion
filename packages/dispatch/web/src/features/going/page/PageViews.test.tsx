import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { changePlan, planRow } from "../plan-card/plan-fixture";
import type { ChangePlan } from "../plan-card/run-api";
import { type PageBarModel, PagePlanBar } from "./PagePlanBar";
import { RunChip } from "./RunChip";

function barModel(plan: ChangePlan, shape: Partial<PageBarModel> = {}): PageBarModel {
  return {
    approve: () => undefined,
    busy: undefined,
    drawn: plan.rows?.length ?? 0,
    edits: {},
    left: [],
    onOpen: () => undefined,
    phase: "review",
    plan,
    pressedEarly: false,
    readable: true,
    reject: () => undefined,
    ticks: {},
    undo: undefined,
    undone: undefined,
    values: {},
    waitsForChanges: false,
    ...shape,
  };
}

const EARLY = "New changes came into view. Press Approve again.";

const REVERSED = { field: "priority", message: "reversed", ok: true };

function show(node: React.ReactNode): void {
  render(<MemoryRouter>{node}</MemoryRouter>);
}

test("the chip names how the run stands and what it was asked", () => {
  show(
    <RunChip
      kind="working"
      onDismiss={undefined}
      onOpen={() => undefined}
      title="set DEMO-1 to P1"
      word="Working"
    />
  );
  expect(screen.getByTestId("going-chip-text")).toHaveTextContent("Working · set DEMO-1 to P1");
});

test("the chip opens its run", async () => {
  let opened = 0;
  show(
    <RunChip
      kind="approval"
      onDismiss={undefined}
      onOpen={() => {
        opened += 1;
      }}
      title="split DEMO-1"
      word="Needs you"
    />
  );
  await userEvent.setup().click(screen.getByTestId("going-chip-open"));
  expect(opened).toBe(1);
});

test("a run that still works cannot be hidden, and one that ended can", () => {
  show(
    <RunChip
      kind="done"
      onDismiss={() => undefined}
      onOpen={() => undefined}
      title="set DEMO-1 to P1"
      word="Done"
    />
  );
  expect(screen.getByTestId("going-chip-hide")).toBeInTheDocument();
});

test("the page bar counts the plan and says what the page draws", () => {
  const plan = changePlan([planRow(0), planRow(1, { issue: "DEMO-1", item: "DEMO-1" })]);
  show(<PagePlanBar model={barModel(plan, { drawn: 1 })} />);
  expect(screen.getByTestId("going-page-bar")).toHaveTextContent("2 changes on 2 issues planned");
  expect(screen.getByTestId("going-page-bar-drawn")).toHaveTextContent(
    "1 of 2 drawn on the page; the plan card holds them all"
  );
});

test("the page bar counts only the changes the person kept ticked", () => {
  const plan = changePlan([planRow(0), planRow(1, { issue: "DEMO-1", item: "DEMO-1" })]);
  show(<PagePlanBar model={barModel(plan, { drawn: 1, ticks: { 1: false } })} />);
  expect(screen.getByTestId("going-page-bar")).toHaveTextContent("1 change on 1 issue planned");
});

test("the page bar approves the plan", async () => {
  let approved = 0;
  const plan = changePlan([planRow(0)]);
  show(
    <PagePlanBar
      model={barModel(plan, {
        approve: () => {
          approved += 1;
        },
      })}
    />
  );
  await userEvent.setup().click(screen.getByRole("button", { name: /Approve/u }));
  expect(approved).toBe(1);
});

test("the page bar refuses Approve until the plan can be read, and passes a press on to the run, which decides", async () => {
  let approved = 0;
  const plan = changePlan([planRow(0)]);
  show(
    <PagePlanBar
      model={barModel(plan, {
        approve: () => {
          approved += 1;
        },
        readable: false,
      })}
    />
  );
  const button = screen.getByRole("button", { name: /Approve/u });
  expect(button).toHaveAttribute("aria-disabled", "true");
  expect(screen.queryByText(EARLY)).toBeNull();
  await userEvent.setup().click(button);
  expect(approved).toBe(1);
});

test("after a press inside the wait the page bar says beside Approve that new changes came into view", () => {
  const plan = changePlan([planRow(0)]);
  show(<PagePlanBar model={barModel(plan, { pressedEarly: true, readable: false })} />);
  expect(screen.getByTestId("going-page-bar")).toHaveTextContent(EARLY);
  expect(screen.getByRole("button", { name: /Approve/u })).toHaveAccessibleDescription(EARLY);
});

test("the page bar says the changes are being made", () => {
  const plan = changePlan([planRow(0, { state: "approved" })], { state: "approved" });
  show(<PagePlanBar model={barModel(plan, { phase: "landing" })} />);
  expect(screen.getByTestId("going-page-bar")).toHaveTextContent("Making the changes…");
});

test("the page bar names what was made and offers Undo", async () => {
  const plan = changePlan([planRow(0, { state: "done" }), planRow(1, { state: "skipped" })], {
    state: "done",
  });
  let undone = 0;
  show(
    <PagePlanBar
      model={barModel(plan, {
        phase: "result",
        undo: () => {
          undone += 1;
        },
      })}
    />
  );
  expect(screen.getByTestId("going-page-bar")).toHaveTextContent("Made 1 change");
  await userEvent.setup().click(screen.getByRole("button", { name: "Undo" }));
  expect(undone).toBe(1);
});

test("the page bar opens the conversation in the bar", async () => {
  let opened = 0;
  show(
    <PagePlanBar
      model={barModel(changePlan([planRow(0)]), {
        onOpen: () => {
          opened += 1;
        },
      })}
    />
  );
  await userEvent.setup().click(screen.getByRole("button", { name: "Conversation" }));
  expect(opened).toBe(1);
});

test("the page bar keeps Approve, Discard and Conversation in one group, so a narrow bar wraps them together", () => {
  show(<PagePlanBar model={barModel(changePlan([planRow(0)]))} />);
  const bar = screen.getByTestId("going-page-bar");
  const actions = screen.getByTestId("going-page-bar-actions");
  expect(actions.parentElement).toBe(bar);
  for (const name of [/Approve/u, "Discard", "Conversation"]) {
    expect(actions).toContainElement(screen.getByRole("button", { name }));
  }
  expect(actions).not.toContainElement(screen.getByTestId("going-page-bar-drawn"));
});

test("the page bar's result keeps Undo beside Conversation", () => {
  const plan = changePlan([planRow(0, { state: "done" })], { state: "done" });
  show(<PagePlanBar model={barModel(plan, { phase: "result", undo: () => undefined })} />);
  const actions = screen.getByTestId("going-page-bar-actions");
  expect(actions).toContainElement(screen.getByRole("button", { name: "Undo" }));
  expect(actions).toContainElement(screen.getByRole("button", { name: "Conversation" }));
});

test("the page bar says the words the card says about what was made", () => {
  const plan = changePlan([planRow(0, { state: "done" }), planRow(1, { state: "done" })], {
    state: "done",
  });
  show(<PagePlanBar model={barModel(plan, { phase: "result", undo: () => undefined })} />);
  expect(screen.getByTestId("going-page-bar")).toHaveTextContent("Made 2 changes");
});

test("the page bar says what Undo reversed, and offers Undo no more", () => {
  const plan = changePlan([planRow(0, { state: "done" }), planRow(1, { state: "done" })], {
    state: "done",
  });
  show(
    <PagePlanBar
      model={barModel(plan, {
        phase: "result",
        undo: () => undefined,
        undone: {
          lines: [
            { fields: [REVERSED], plan: 1, row: 0 },
            { fields: [REVERSED], plan: 1, row: 1 },
          ],
          run: "run-1",
        },
      })}
    />
  );
  expect(screen.getByTestId("going-page-bar")).toHaveTextContent("Undone");
  expect(screen.getByTestId("going-page-bar")).not.toHaveTextContent("Made");
  expect(screen.queryByRole("button", { name: "Undo" })).toBeNull();
});

test("the page bar counts the changes Undo could not reverse", () => {
  const plan = changePlan([planRow(0, { state: "done" }), planRow(1, { state: "done" })], {
    state: "done",
  });
  show(
    <PagePlanBar
      model={barModel(plan, {
        phase: "result",
        undone: {
          lines: [
            { fields: [REVERSED], plan: 1, row: 0 },
            {
              fields: [{ field: "priority", message: "changed since", ok: false }],
              plan: 1,
              row: 1,
            },
          ],
          run: "run-1",
        },
      })}
    />
  );
  expect(screen.getByTestId("going-page-bar")).toHaveTextContent("Undone 1 of 2 changes");
});
