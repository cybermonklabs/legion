import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
import { ACTION_BOUND_MS } from "../../../components/focus-place";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  ASKED,
  type Bar,
  flush,
  give,
  message,
  openBar,
  planFoot,
  planRowElement,
  planSeen,
  runOf,
  runView,
  startRun,
  writes,
} from "./plan-bar-fixture";
import { changePlan, planRow } from "./plan-fixture";
import type { ChangeRun, PlanRow, UndoAnswer } from "./run-api";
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

const IN_FLIGHT = {
  code: "KEY_IN_FLIGHT",
  error:
    "Another attempt under this Idempotency-Key took the request over; this attempt was not run: ask again under the same key.",
};

const UNDO_UNDER_WAY =
  "Another undo of this run is already under way. Its result shows here when it ends.";

const UNDO_UNDER_WAY_LATE =
  "Another undo of this run is already under way. Press Undo again in a moment to see what it changed.";

const bothLines = [
  { fields: [reversed], plan: 1, row: 0 },
  { fields: [reversed], plan: 1, row: 1 },
];

const bothReversed: UndoAnswer = { lines: bothLines, run: "run-1" };

async function undoWhileAnotherRuns(bar: Bar, answer: () => UndoAnswer): Promise<void> {
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", answer);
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
}

test("an Undo sent while another undo of the run still writes waits for it and shows what it undid", async () => {
  const bar = openBar();
  let asked = 0;
  try {
    await undoWhileAnotherRuns(bar, () => {
      asked += 1;
      if (asked < 3) throw new ApiError(409, IN_FLIGHT, 1000);
      bar.runs.set("run-1", {
        ...runOf(bar, "run-1"),
        reversals: bothLines,
        undoable: false,
      });
      return bothReversed;
    });
    await tick(2500, 250);
    await flush();
    expect(asked).toBe(3);
    expect(planFoot().textContent).toBe("Undone");
    expect(runView().textContent).not.toContain("Idempotency-Key");
  } finally {
    bar.restore();
  }
});

test("an Undo that another undo of the run outlasts says so, and shows that undo's result as Dispatch keeps it", async () => {
  const bar = openBar();
  try {
    await undoWhileAnotherRuns(bar, () => {
      throw new ApiError(409, IN_FLIGHT, 1000);
    });
    await tick(ACTION_BOUND_MS + 1000, 500);
    await flush();
    expect(runView().textContent).toContain(UNDO_UNDER_WAY);
    expect(runView().textContent).not.toContain("Idempotency-Key");
    expect(runView().textContent).not.toContain("Dispatch did not answer the undo.");
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      reversals: [{ fields: [reversed], plan: 1, row: 0 }],
      undoable: true,
    });
    await tick(1500, 250);
    await flush();
    expect(planRowElement(0).getAttribute("data-plan-mark")).toBe("undone");
    expect(planRowElement(1).getAttribute("data-plan-mark")).toBe("done");
    expect(runView().textContent).not.toContain(UNDO_UNDER_WAY);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      reversals: bothLines,
      undoable: false,
    });
    await tick(1500, 250);
    await flush();
    expect(planFoot().textContent).toBe("Undone");
    expect(runView().textContent).not.toContain(UNDO_UNDER_WAY);
  } finally {
    bar.restore();
  }
});

test("an Undo that another undo of the run outlasts asks for a second press when no result is kept within 20 s", async () => {
  const bar = openBar();
  try {
    await undoWhileAnotherRuns(bar, () => {
      throw new ApiError(409, IN_FLIGHT, 1000);
    });
    await tick(ACTION_BOUND_MS + 1000, 500);
    await flush();
    expect(runView().textContent).toContain(UNDO_UNDER_WAY);
    await tick(20_000, 1000);
    await flush();
    expect(runView().textContent).toContain(UNDO_UNDER_WAY_LATE);
    expect(runView().textContent).not.toContain(UNDO_UNDER_WAY);
    expect(within(planFoot()).getByRole("button", { name: "Undo" })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("an Undo pressed in a second tab while the first tab's undo still writes shows that undo's result once Dispatch keeps it", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => {
    throw new ApiError(409, IN_FLIGHT, 1000);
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
    bar.reopen({ forgetReads: true });
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Open" }));
    await flush();
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await tick(ACTION_BOUND_MS + 1000, 500);
    await flush();
    expect(runView().textContent).toContain(UNDO_UNDER_WAY);
    expect(runView().textContent).not.toContain("Idempotency-Key");
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      reversals: bothLines,
      undoable: false,
    });
    await tick(1500, 250);
    await flush();
    expect(planFoot().textContent).toBe("Undone");
    expect(runView().textContent).not.toContain(UNDO_UNDER_WAY);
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

const MAY_HAVE_BEEN_MADE =
  "This change may have been made. Undo cannot tell, so it was not undone. Check it.";

const mayHaveBeenMade = { field: "change", message: MAY_HAVE_BEEN_MADE, ok: false };

const doneThenUnknown: PlanRow[] = [
  { ...planRow(0), state: "done" },
  { ...planRow(1, { issue: "DEMO-16", item: "DEMO-16" }), state: "unknown" },
];

test("an Undo that names a change that may have been made counts it as not undone, and says so under its row", async () => {
  const bar = openBar();
  try {
    await undoWith(
      bar,
      {
        lines: [
          { fields: [reversed], plan: 1, row: 0 },
          { fields: [mayHaveBeenMade], plan: 1, row: 1 },
        ],
        run: "run-1",
      },
      doneThenUnknown
    );
    expect(planFoot().textContent).toBe("Undone 1 of 2 changes");
    expect(spoken()).toBe("Undone 1 of 2 changes");
    expect(header()).toContain("Plan · undone in part");
    expect(planRowElement(0).getAttribute("data-plan-mark")).toBe("undone");
    expect(planRowElement(1).getAttribute("data-plan-mark")).toBe("unknown");
    expect(planRowElement(1).textContent).toContain(MAY_HAVE_BEEN_MADE);
    expect(planRowElement(1).textContent).not.toContain("Change stays");
  } finally {
    bar.restore();
  }
});

test("a run opened again after its Undo counts a change that may have been made as not undone", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVERSAL}`, () => new Promise(() => undefined));
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(doneThenUnknown, { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await flush();
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      reversals: [
        { fields: [reversed], plan: 1, row: 0 },
        { fields: [mayHaveBeenMade], plan: 1, row: 1 },
      ],
      undoable: false,
    });
    bar.reopen({ forgetReads: true });
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Open" }));
    await flush();
    expect(planFoot().textContent).toBe("Undone 1 of 2 changes");
    expect(header()).toContain("Plan · undone in part");
    expect(planRowElement(1).getAttribute("data-plan-mark")).toBe("unknown");
    expect(planRowElement(1).textContent).toContain(MAY_HAVE_BEEN_MADE);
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

test("Undo's sentence counts only the changes that Undo can reverse", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        [
          { ...planRow(0), state: "done" },
          { ...message, state: "done" },
          { ...planRow(2, { issue: "DEMO-16", item: "DEMO-16", undoable: false }), state: "done" },
          { ...planRow(3, { issue: "DEMO-17", item: "DEMO-17" }), state: "done" },
        ],
        { state: "done" }
      ),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(planFoot().textContent).toBe(
      "Made 4 changesUndo reverses 2 of the 4 changes that were made, newest first. Undo leaves a sent message sent.Undo"
    );
  } finally {
    bar.restore();
  }
});

const oneAlreadySo: PlanRow[] = [
  { ...planRow(0), state: "done" },
  {
    ...planRow(1, { issue: "DEMO-16", item: "DEMO-16" }),
    reason: "It already was so.",
    state: "done",
    unchanged: true,
  },
];

test("a change that found its item already so counts as no change, and Undo does not offer to reverse it", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(oneAlreadySo, { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(planFoot().textContent).toBe(
      "Made 1 change. 1 already was soUndo reverses the 1 change that was made, newest first.Undo"
    );
    expect(planRowElement(1).textContent).toContain("It already was so.");
  } finally {
    bar.restore();
  }
});

test("an Undo of every change that was made says Undone, though a row found its item already so", async () => {
  const bar = openBar();
  try {
    await undoWith(
      bar,
      { lines: [{ fields: [reversed], plan: 1, row: 0 }], run: "run-1" },
      oneAlreadySo
    );
    expect(planFoot().textContent).toBe("Undone");
    expect(header()).toContain("Plan · undone");
    expect(planRowElement(1).getAttribute("data-plan-mark")).toBe("done");
  } finally {
    bar.restore();
  }
});

test("an Undo that restored one value of a change and kept another says which was undone and which stays", async () => {
  const bar = openBar();
  const both = planRow(0, {
    after: { priority: 1, status: "done" },
    before: { priority: null, priority_from: null, resolved_priority: null, status: "todo" },
    fields: ["priority", "status"],
  });
  try {
    await undoWith(
      bar,
      {
        lines: [{ fields: [reversed, { ...changed, field: "status" }], plan: 1, row: 0 }],
        run: "run-1",
      },
      [{ ...both, state: "done" }]
    );
    expect(planFoot().textContent).toBe("Undone in part");
    expect(spoken()).toBe("Undone in part");
    expect(header()).toContain("Plan · undone in part");
    expect(planRowElement(0).textContent).toContain("Undone in part");
    expect(planRowElement(0).textContent).toContain("Priority undone.");
    expect(planRowElement(0).textContent).toContain(
      "Status stays: it changed after this run, by ben@example.com."
    );
  } finally {
    bar.restore();
  }
});

test("a screen reader hears each change that fails as it lands, and again in the result", async () => {
  const bar = openBar();
  const rows = [
    planRow(0),
    planRow(1, { issue: "DEMO-16", item: "DEMO-16" }),
    planRow(2, { issue: "DEMO-17", item: "DEMO-17" }),
  ];
  const landing = (states: readonly Partial<PlanRow>[], shape: Partial<ChangeRun> = {}) =>
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        rows.map((row, at) => ({ ...row, state: "approved" as const, ...states[at] })),
        { state: shape.state === "done" ? "done" : "approved" }
      ),
      ...shape,
    });
  const failed = { reason: "The issue is closed", state: "failed" as const };
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(
      rows.map((row) => ({ ...row, state: "approved" as const })),
      { state: "approved" }
    )
  );
  try {
    await planSeen(bar, changePlan(rows));
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(spoken()).toBe("Making the changes");
    landing([{ state: "done" }, failed]);
    await give(bar, "run-1", "row", { plan: 1, row: 1 });
    expect(spoken()).toStartWith("Making the changes. Not made: ");
    expect(spoken()).toContain("DEMO-16");
    expect(spoken()).not.toContain("DEMO-17");
    landing([{ state: "done" }, failed, failed]);
    await give(bar, "run-1", "row", { plan: 1, row: 2 });
    expect(spoken()).toContain("DEMO-17");
    landing([{ state: "done" }, failed, failed], { state: "done", undoable: true });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(spoken()).toStartWith("Made 1 of 3 changes. Not made, 2 changes: ");
    expect(spoken()).toContain("DEMO-17");
  } finally {
    bar.restore();
  }
});

test("a change that Dispatch tries again says which of its three tries it is on while the run works", async () => {
  const bar = openBar();
  const rows = [planRow(0), planRow(1, { issue: "DEMO-16", item: "DEMO-16" })];
  const again = "Dispatch could not make this change yet and tries again";
  const landing = (states: readonly Partial<PlanRow>[], shape: Partial<ChangeRun> = {}) =>
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        rows.map((row, at) => ({ ...row, state: "approved" as const, ...states[at] })),
        { state: shape.state === "done" ? "done" : "approved" }
      ),
      ...shape,
    });
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(
      rows.map((row) => ({ ...row, state: "approved" as const })),
      { state: "approved" }
    )
  );
  try {
    await planSeen(bar, changePlan(rows));
    await bar.user.click(screen.getByRole("button", { name: "Approve 2 changes" }));
    await flush();
    landing([{ tries: 1 }]);
    await give(bar, "run-1", "row", { plan: 1, row: 0 });
    expect(planRowElement(0).textContent).not.toContain(again);
    landing([{ tries: 2 }]);
    await give(bar, "run-1", "row", { plan: 1, row: 0 });
    expect(planRowElement(0).textContent).toContain(`${again} (try 2 of 3)`);
    expect(planRowElement(1).textContent).not.toContain(again);
    landing([{ tries: 3 }]);
    await give(bar, "run-1", "row", { plan: 1, row: 0 });
    expect(planRowElement(0).textContent).toContain(`${again} (try 3 of 3)`);
    landing(
      [
        { reason: "The issue is busy", state: "failed", tries: 3 },
        { state: "done", tries: 1 },
      ],
      {
        state: "done",
      }
    );
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(planRowElement(0).textContent).toContain("The issue is busy");
    expect(planRowElement(0).textContent).not.toContain(again);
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

const SIGN_IN_UNCONFIRMED =
  "Dispatch could not confirm your sign-in, so it did not make this change. Ask for it again in a minute.";

async function failedAfter(
  bar: Bar,
  rows: readonly PlanRow[],
  plan: "approved" | "done"
): Promise<void> {
  await startRun(bar);
  bar.runs.set("run-1", {
    ...runOf(bar, "run-1"),
    plan: changePlan(rows, { state: plan }),
    state: "failed",
    stop_reason: "CALL_FAILED: the agent could not finish this run",
  });
  await give(bar, "run-1", "end", { offers: [], state: "failed" });
}

test("a run that failed before an approved change was made offers Continue, which continues the run", async () => {
  const bar = openBar();
  try {
    await failedAfter(
      bar,
      [
        { ...planRow(0), reason: SIGN_IN_UNCONFIRMED, state: "failed", tries: 3 },
        { ...planRow(1, { issue: "DEMO-16", item: "DEMO-16" }), state: "approved" },
      ],
      "approved"
    );
    expect(planRowElement(0).getAttribute("data-plan-mark")).toBe("failed");
    expect(planRowElement(0).textContent).toContain(SIGN_IN_UNCONFIRMED);
    expect(planRowElement(1).getAttribute("data-plan-mark")).toBe("not-done");
    const before = writes(bar, "POST", "/api/v2/going-runs").length;
    await act(async () => within(runView()).getByRole("button", { name: "Continue" }).click());
    await flush();
    await tick(300, 50);
    const sent = writes(bar, "POST", "/api/v2/going-runs");
    expect(sent).toHaveLength(before + 1);
    expect(sent.at(-1)).toEqual(expect.objectContaining({ continues: "run-1", words: ASKED }));
  } finally {
    bar.restore();
  }
});

test("a run that failed after it made every approved change offers no Continue", async () => {
  const bar = openBar();
  try {
    await failedAfter(bar, twoDone, "done");
    expect(planRowElement(1).getAttribute("data-plan-mark")).toBe("done");
    expect(within(runView()).queryByRole("button", { name: "Continue" })).toBeNull();
    expect(within(runView()).queryByRole("button", { name: "Try again" })).toBeNull();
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

const statusBack = { field: "status", message: "reversed", ok: true };

const issueStays = {
  beside: true,
  field: "issue",
  message: "the issue it made stays, closed; Undo does not delete an issue",
  ok: false,
};

test("an Undo that took back each field of a change reads Undone, with what stays beside it under the row", async () => {
  const bar = openBar();
  try {
    await undoWith(
      bar,
      { lines: [{ fields: [statusBack, issueStays], plan: 1, row: 0 }], run: "run-1" },
      [{ ...planRow(0), state: "done" }]
    );
    expect(planFoot().textContent).toBe("Undone");
    expect(planRowElement(0).getAttribute("data-plan-mark")).toBe("undone");
    expect(planRowElement(0).textContent).toContain(
      "Issue stays: the issue it made stays, closed; Undo does not delete an issue."
    );
    expect(planRowElement(0).textContent).not.toContain("Status undone.");
  } finally {
    bar.restore();
  }
});

test("an Undo under a hidden plan that took back each field of a change reads Undone", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVERSAL}`, () => ({
    lines: [{ fields: [statusBack, issueStays], plan: 1, row: 0 }],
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
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      reversals: [{ fields: [statusBack, issueStays], plan: 1, row: 0 }],
      undoable: false,
    });
    await bar.user.click(within(runView()).getByRole("button", { name: "Undo" }));
    await flush();
    expect(runView().textContent).not.toContain("Nothing undone");
    expect(runView().textContent).toContain("Undone");
  } finally {
    bar.restore();
  }
});
