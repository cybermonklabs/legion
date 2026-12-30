import { expect, test } from "bun:test";

import { changePlan, changeRun, planRow } from "../plan-card/plan-fixture";
import { chipWord, drawnWords } from "./going-words";

test("a run that is still reading says it works", () => {
  expect(chipWord(changeRun())).toBe("Working");
});

test("a run whose plan waits says it needs approval", () => {
  const run = changeRun({ plan: changePlan([planRow(0)]), state: "waiting" });
  expect(chipWord(run)).toBe("Needs approval");
});

test("a run making the changes it was given says it works", () => {
  const run = changeRun({
    plan: changePlan([planRow(0, { state: "approved" })], { state: "approved" }),
    state: "working",
  });
  expect(chipWord(run)).toBe("Working");
});

test("a run that made its changes says it is done", () => {
  const run = changeRun({
    plan: changePlan([planRow(0, { state: "done" })], { state: "done" }),
    state: "done",
  });
  expect(chipWord(run)).toBe("Done");
});

test("a run that answered a question says it is done", () => {
  expect(chipWord(changeRun({ state: "done" }))).toBe("Done");
});

test("a run that failed says so", () => {
  expect(chipWord(changeRun({ state: "failed", stop_reason: "MODEL_UNREACHABLE" }))).toBe("Failed");
});

test("a run the person stopped says it stopped", () => {
  expect(chipWord(changeRun({ state: "stopped", stop_reason: "STOPPED" }))).toBe("Stopped");
});

test("a plan the person rejected leaves the chip nothing to say", () => {
  const run = changeRun({
    plan: changePlan([planRow(0, { state: "skipped" })], { state: "rejected" }),
    state: "stopped",
    stop_reason: "PLAN_REJECTED",
  });
  expect(chipWord(run)).toBeUndefined();
});

test("no run leaves the chip nothing to say", () => {
  expect(chipWord(undefined)).toBeUndefined();
});

test("the bar says when the page draws every change of the plan", () => {
  expect(drawnWords(3, 3)).toBe("All 3 drawn on the page; the plan card holds them too");
});

test("the bar says how many of the changes the page draws", () => {
  expect(drawnWords(1, 3)).toBe("1 of 3 drawn on the page; the plan card holds them all");
});

test("the bar counts one change in words of its own", () => {
  expect(drawnWords(1, 1)).toBe("The one change is drawn on the page; the plan card holds it too");
});
