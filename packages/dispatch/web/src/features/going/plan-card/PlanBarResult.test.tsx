import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { realClock } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  type Bar,
  flush,
  give,
  openBar,
  planFoot,
  planRowElement,
  planSeen,
  runOf,
  runView,
  startRun,
} from "./plan-bar-fixture";
import { changePlan, planRow } from "./plan-fixture";
import type { PlanRow, UndoAnswer } from "./run-api";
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

const twoDone: PlanRow[] = [
  { ...planRow(0), state: "done" },
  { ...planRow(1, { issue: "DEMO-16", item: "DEMO-16" }), state: "done" },
];

const changed = {
  by: { id: "ben@example.com", kind: "user" },
  field: "priority",
  message: "kept; the field is no longer the run's change",
  ok: false,
};

const claimed = { field: "priority", message: "cannot restore another person's claim", ok: false };

const reversed = { field: "priority", message: "reversed", ok: true };

async function undoWith(bar: Bar, answer: UndoAnswer | null, rows = twoDone): Promise<void> {
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => answer);
  await startRun(bar);
  bar.runs.set("run-1", {
    ...runOf(bar, "run-1"),
    plan: changePlan(rows, { state: "done" }),
    state: "done",
    undoable: true,
  });
  await give(bar, "run-1", "end", { offers: [], state: "done" });
  bar.runs.set("run-1", { ...runOf(bar, "run-1"), undoable: false });
  await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
  await flush();
}

function spoken(): string {
  return within(runView()).getByRole("status").textContent ?? "";
}

function header(): string {
  return screen.getByRole("region", { name: "Plan" }).querySelector("header")?.textContent ?? "";
}

test("an Undo that kept every value says nothing was undone, and why each value stayed", async () => {
  const bar = openBar();
  try {
    await undoWith(bar, {
      lines: [
        { fields: [changed], plan: 1, row: 0 },
        { fields: [claimed], plan: 1, row: 1 },
      ],
      run: "run-1",
    });
    expect(planFoot().textContent).toBe("Nothing undone");
    expect(spoken()).toBe("Nothing undone");
    expect(header()).toContain("Plan · not undone");
    expect(planRowElement(0).getAttribute("data-plan-mark")).toBe("done");
    expect(planRowElement(0).textContent).toContain(
      "Priority stays: it changed after this run, by ben@example.com."
    );
    expect(planRowElement(1).textContent).toContain(
      "Priority stays: another person holds the claim now."
    );
  } finally {
    bar.restore();
  }
});

test("an Undo that reversed some values counts them", async () => {
  const bar = openBar();
  try {
    await undoWith(bar, {
      lines: [
        { fields: [reversed], plan: 1, row: 0 },
        { fields: [changed], plan: 1, row: 1 },
      ],
      run: "run-1",
    });
    expect(planFoot().textContent).toBe("Undone 1 of 2 changes");
    expect(spoken()).toBe("Undone 1 of 2 changes");
    expect(header()).toContain("Plan · undone in part");
    expect(planRowElement(0).getAttribute("data-plan-mark")).toBe("undone");
    expect(planRowElement(1).getAttribute("data-plan-mark")).toBe("done");
  } finally {
    bar.restore();
  }
});

test("an Undo Dispatch refuses says its reason, claims nothing, and can be pressed again", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => {
    throw new ApiError(409, {
      code: "RUN_UNDO_REFUSED",
      error: "the run's original credential no longer permits undo",
    });
  });
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(twoDone, { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await flush();
    expect(runView().textContent).toContain(
      "The run's original credential no longer permits undo."
    );
    expect(planFoot().textContent).toContain("Made 2 changes");
    expect(header()).not.toContain("undo");
    expect(within(planFoot()).getByRole("button", { name: "Undo" })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("an Undo that reversed every value says Undone", async () => {
  const bar = openBar();
  try {
    await undoWith(bar, {
      lines: [
        { fields: [reversed], plan: 1, row: 0 },
        { fields: [reversed], plan: 1, row: 1 },
      ],
      run: "run-1",
    });
    expect(planFoot().textContent).toBe("Undone");
    expect(header()).toContain("Plan · undone");
    expect(planRowElement(1).getAttribute("data-plan-mark")).toBe("undone");
  } finally {
    bar.restore();
  }
});

test("an Undo whose answer did not come back claims nothing", async () => {
  const bar = openBar();
  try {
    await undoWith(bar, null);
    expect(planFoot().textContent).toBe("Undo sent. Dispatch did not say what it reversed.");
    expect(runView().querySelector('[data-plan-mark="undone"]')).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a run that fails after approval says why under what it made", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        [
          { ...planRow(0), state: "done" },
          { ...planRow(1), state: "approved" },
        ],
        { state: "approved" }
      ),
      state: "failed",
      stop_reason: "AGENT_KILLED: the agent process ended",
    });
    await give(bar, "run-1", "end", { offers: [], state: "failed" });
    expect(planFoot().textContent).toContain("Made 1 of 2 changes");
    expect(runView().textContent).toContain(
      "Dispatch's agent stopped while it worked on this run."
    );
  } finally {
    bar.restore();
  }
});

test("a priority an issue takes from its parent reads as that priority", async () => {
  const bar = openBar();
  try {
    await planSeen(
      bar,
      changePlan([
        planRow(0, {
          after: { priority: 2 },
          before: { priority: null, priority_from: "DEMO-1", resolved_priority: 1 },
        }),
      ])
    );
    expect(planRowElement(0).textContent).toContain("P1, from DEMO-1");
    expect(planRowElement(0).textContent).not.toContain("No priority");
  } finally {
    bar.restore();
  }
});

test("each new issue's title box has a name of its own", async () => {
  const bar = openBar();
  const newIssue = (row: number, title: string) =>
    planRow(row, {
      after: { title },
      before: null,
      class: "create_plain",
      fields: ["issue"],
      issue: undefined,
      item: "DEMO",
    });
  try {
    await planSeen(
      bar,
      changePlan([newIssue(0, "Parse footnotes"), newIssue(1, "Draw footnotes")])
    );
    expect(
      within(runView()).getByRole<HTMLInputElement>("textbox", {
        name: "Title of the new issue in row 1",
      }).value
    ).toBe("Parse footnotes");
    expect(
      within(runView()).getByRole<HTMLInputElement>("textbox", {
        name: "Title of the new issue in row 2",
      }).value
    ).toBe("Draw footnotes");
  } finally {
    bar.restore();
  }
});

const REVERSAL = "/api/v2/going-runs/run-1/reversal";

async function madeTwo(bar: Bar): Promise<void> {
  await startRun(bar);
  bar.runs.set("run-1", {
    ...runOf(bar, "run-1"),
    plan: changePlan(twoDone, { state: "done" }),
    state: "done",
    undoable: true,
  });
  await give(bar, "run-1", "end", { offers: [], state: "done" });
}

test("a run opened again after an Undo whose answer was lost shows what its reversals say", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVERSAL}`, () => new Promise(() => undefined));
  try {
    await madeTwo(bar);
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await flush();
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      reversals: [
        { fields: [reversed], plan: 1, row: 0 },
        { fields: [changed], plan: 1, row: 1 },
      ],
      undoable: false,
    });
    bar.reopen({ forgetReads: true });
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Open" }));
    await flush();
    expect(planFoot().textContent).toBe("Undone 1 of 2 changes");
    expect(header()).toContain("Plan · undone in part");
    expect(planRowElement(0).getAttribute("data-plan-mark")).toBe("undone");
    expect(planRowElement(1).textContent).toContain(
      "Priority stays: it changed after this run, by ben@example.com."
    );
  } finally {
    bar.restore();
  }
});

test("Undo is offered again while the run can be undone, also after an Undo that kept a change", async () => {
  const bar = openBar();
  const closed = {
    field: "priority",
    message: "the issue is closed; open it again to undo this change",
    ok: false,
  };
  bar.answers.set(`PUT ${REVERSAL}`, () => {
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      reversals: [{ fields: [reversed], plan: 1, row: 0 }],
      undoable: true,
    });
    return {
      lines: [
        { fields: [reversed], plan: 1, row: 0 },
        { fields: [closed], plan: 1, row: 1 },
      ],
      run: "run-1",
    };
  });
  try {
    await madeTwo(bar);
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await flush();
    expect(planFoot().textContent).toContain("Undone 1 of 2 changes");
    expect(planRowElement(1).textContent).toContain(
      "Priority stays: the issue is closed; open it again to undo this change."
    );
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await flush();
    expect(bar.sent.filter((one) => one.path === REVERSAL)).toHaveLength(2);
  } finally {
    bar.restore();
  }
});

test("a run whose plan is hidden now but whose changes can be undone says so, and offers Undo", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVERSAL}`, () => ({
    lines: [{ fields: [reversed], plan: 1, row: 0 }],
    run: "run-1",
  }));
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: undefined,
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(runView().textContent).toContain(
      "Something in this plan is hidden from you now, so Dispatch does not show it. Undo reverses the changes it made on the issues you can see."
    );
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      reversals: [{ fields: [reversed], plan: 1, row: 0 }],
      undoable: false,
    });
    await bar.user.click(within(runView()).getByRole("button", { name: "Undo" }));
    await flush();
    expect(bar.sent.filter((one) => one.path === REVERSAL)).toHaveLength(1);
    expect(runView().textContent).toContain("Undone");
  } finally {
    bar.restore();
  }
});
