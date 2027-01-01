import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen } from "@testing-library/react";

import { realClock } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { flush, give, openBar, planFoot, planSeen, runOf } from "./plan-bar-fixture";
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
