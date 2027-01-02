import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { type Bar, give, openBar, runOf, runView, startRun } from "./plan-bar-fixture";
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

const ANSWER = "DEMO-15 is in progress.";

function working(): HTMLElement | null {
  return runView().querySelector<HTMLElement>("[data-plan-working]");
}

function liveLines(): readonly string[] {
  return [...runView().querySelectorAll<HTMLElement>("[data-plan-step-running]")].map(
    (line) => line.textContent ?? ""
  );
}

function shownSteps(): readonly string[] {
  const list = runView().querySelector<HTMLElement>("[data-plan-steps] [data-plan-done-steps]");
  return [...(list?.querySelectorAll("li") ?? [])].map((line) => line.textContent ?? "");
}

let step = 0;

async function started(bar: Bar, label: string): Promise<number> {
  step += 1;
  await give(bar, "run-1", "call", { call: 1, label, state: "running", step });
  return step;
}

async function done(bar: Bar, label: string, more: Record<string, unknown> = {}): Promise<void> {
  step += 1;
  await give(bar, "run-1", "call", { call: 1, label, state: "done", step, ...more });
}

async function answered(bar: Bar, working_ms: number): Promise<void> {
  bar.runs.set("run-1", {
    ...runOf(bar, "run-1"),
    reply: ANSWER,
    state: "done",
    used: { calls: 3, tokens: 9_000, working_ms },
  });
  await give(bar, "run-1", "reply", { items: [], text: ANSWER });
  await give(bar, "run-1", "end", { offers: [], state: "done" });
}

test("Enter shows Thinking with its seconds from 0 s at once, and the seconds count on", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    expect(working()?.textContent).toBe("Thinking… 0 s");
    await tick(3_000, 500);
    expect(working()?.textContent).toBe("Thinking… 3 s");
    await tick(62_000, 1_000);
    expect(working()?.textContent).toBe("Thinking… 1 min 5 s");
  } finally {
    bar.restore();
  }
});

test("only the newest running line carries the run's seconds, and past three the rest fold into one line", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await started(bar, "Reading DEMO-15");
    await tick(2_000, 500);
    expect(liveLines()).toEqual(["Reading DEMO-15… 2 s"]);
    expect(working()).toBeNull();
    await started(bar, "Reading DEMO-7");
    expect(liveLines()).toEqual(["Reading DEMO-15…", "Reading DEMO-7… 2 s"]);
    await started(bar, "Reading DEMO-8");
    await started(bar, "Reading DEMO-9");
    await started(bar, "Reading DEMO-10");
    const lines = liveLines();
    expect(lines.slice(0, 3)).toEqual(["Reading DEMO-15…", "Reading DEMO-7…", "Reading DEMO-8…"]);
    expect(lines[3]).toMatch(/^and 2 more… [23] s$/u);
    expect(lines).toHaveLength(4);
  } finally {
    bar.restore();
  }
});

test("at most three finished lines show while the run works, and the older ones fold into what they did", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await done(bar, "Read DEMO-1");
    await done(bar, "Searched Dispatch for “board”");
    await done(bar, "Read DEMO-15");
    expect(shownSteps()).toEqual(["Read DEMO-1", "Searched Dispatch for “board”", "Read DEMO-15"]);
    await done(bar, "Read DEMO-7");
    await done(bar, "Read DEMO-8");
    expect(shownSteps()).toEqual(["Read DEMO-15", "Read DEMO-7", "Read DEMO-8"]);
    const steps = runView().querySelector<HTMLElement>("[data-plan-steps]");
    if (steps === null) throw new Error("the run shows no steps");
    const fold = within(steps).getByRole("button", { name: "Read 1 item · searched once" });
    expect(fold.getAttribute("aria-expanded")).toBe("false");
    await bar.user.click(fold);
    expect(shownSteps()).toEqual([
      "Read DEMO-1",
      "Searched Dispatch for “board”",
      "Read DEMO-15",
      "Read DEMO-7",
      "Read DEMO-8",
    ]);
    expect(working()?.textContent).toMatch(/^Thinking… \d s$/u);
  } finally {
    bar.restore();
  }
});

test("the answer folds the steps into the time worked in minutes and what they did by kind", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await done(bar, "Read DEMO-1");
    await done(bar, "Searched Dispatch for “board”");
    await done(bar, "Read DEMO-15");
    await done(bar, "Searched the web for “drag handles”");
    await answered(bar, 108_000);
    const steps = runView().querySelector<HTMLElement>("[data-plan-steps]");
    if (steps === null) throw new Error("the answer shows no steps");
    expect(
      within(steps).getByRole("button", {
        name: "Worked for 1 min 48 s · read 2 items, searched twice",
      })
    ).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("a finished search shows its count of results, and a failed read says why in words", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await done(bar, "Searched Dispatch for “board”", { count: 3, noun: "hit" });
    await done(bar, "Searched DEMO for “drag”", { count: 1, noun: "hit" });
    await done(bar, "Read DEMO-12", { failed: "Could not read DEMO-12: you may not read it" });
    expect(shownSteps()).toEqual([
      "Searched Dispatch for “board” · 3 hits",
      "Searched DEMO for “drag” · 1 hit",
      "Could not read DEMO-12: you may not read it",
    ]);
    const failed = runView().querySelector<HTMLElement>("[data-plan-step-failed]");
    expect(failed?.textContent).toBe("Could not read DEMO-12: you may not read it");
    expect(working()?.textContent).toMatch(/^Thinking… \d s$/u);
    await answered(bar, 4_000);
    expect(runView().querySelector("[data-plan-steps] button")?.textContent).toBe(
      "Worked for 4 s · searched twice, 1 failed"
    );
  } finally {
    bar.restore();
  }
});
