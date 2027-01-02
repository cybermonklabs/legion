import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { realClock } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  flush,
  give,
  openBar,
  planFoot,
  planRowElement,
  planSeen,
  runOf,
  runView,
} from "./plan-bar-fixture";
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

const EARLIER_REFUSAL =
  "this plan was made before an update of Dispatch, so it cannot be approved now: discard it, and ask again to get a new plan";
const NO_UNDO =
  "Undo cannot take back this run here: it made a change before an update of Dispatch in a form this update cannot reverse. Change it back where it was made.";

const earlierRename = planRow(0, {
  after: { title: "Harbour beacons" },
  arguments: { issue: "DEMO-15", title: "Harbour beacons" },
  before: { title: "Harbour lights" },
  fields: ["title"],
  tool: "dispatch_issue_update",
  undoable: undefined,
});

test("a row that an earlier server stored draws with its sentence and state, and Approve shows the words of its refusal", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () => {
    throw new ApiError(409, { code: "GOING_PLAN_FROM_EARLIER", error: EARLIER_REFUSAL });
  });
  try {
    await planSeen(bar, changePlan([earlierRename]));
    const row = planRowElement(0);
    expect(row.textContent).toContain("DEMO-15");
    expect(row.textContent).toContain("Export the board as CSV");
    expect(row.textContent).toContain("TitleHarbour lights→Harbour beacons");
    expect(row.textContent).not.toContain("dispatch_issue_update");
    expect(within(row).getByRole("checkbox")).toBeTruthy();
    await bar.user.click(screen.getByRole("button", { name: "Approve 1 change" }));
    await flush();
    expect(runView().textContent).toContain(
      "This plan was made before an update of Dispatch, so it cannot be approved now: discard it, and ask again to get a new plan."
    );
    expect(planRowElement(0).textContent).not.toContain("Done");
  } finally {
    bar.restore();
  }
});

test("a run that made a change Undo cannot reverse says so where Undo would be, and offers no Undo", async () => {
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([earlierRename]));
    const landed = changePlan([{ ...earlierRename, state: "done" }], { state: "done" });
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      no_undo: NO_UNDO,
      plan: landed,
      state: "done",
      undoable: false,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(planFoot().textContent).toContain("Made 1 change");
    expect(planFoot().querySelector("[data-plan-no-undo]")?.textContent).toBe(NO_UNDO);
    expect(screen.queryByRole("button", { name: "Undo" })).toBeNull();
  } finally {
    bar.restore();
  }
});
