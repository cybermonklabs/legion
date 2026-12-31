import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  ASKED,
  type Bar,
  box,
  flush,
  give,
  openBar,
  runOf,
  runView,
  startRun,
  typeWords,
} from "./plan-bar-fixture";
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

const STEP_STOP =
  "CALL_BUDGET: this run made the 24 model calls a standard run may; Continue starts a follow-up";

const LOST_STOP =
  "AGENT_LOST: this run's agent stopped holding it, and no agent took it up within 3m0s; Continue starts a follow-up";

const TIME_STOP =
  "MODEL_CALL_TIME: the model did not answer in time; Continue starts a new run with a new budget";

function started(bar: Bar): readonly object[] {
  return bar.sent
    .filter((one) => one.method === "POST" && one.path === "/api/v2/going-runs")
    .map((one) => one.body as object);
}

async function chooseLevel(bar: Bar, level: "Deep" | "Fast" | "Standard"): Promise<void> {
  await bar.user.click(screen.getByRole("button", { name: /^Level: /u }));
  await bar.user.click(
    within(screen.getByRole("radiogroup", { name: "Level" })).getByRole("radio", {
      name: new RegExp(`^${level}`, "u"),
    })
  );
  await flush();
}

test("a run asks at Standard and sends no approval mode when the person chose none", async () => {
  const bar = openBar();
  try {
    await flush();
    expect(screen.getByTestId("run-controls").textContent).toContain("Approvals: Ask");
    await startRun(bar);
    const [body] = started(bar);
    expect(body).toEqual(expect.objectContaining({ level: "standard" }));
    expect(Object.hasOwn(body ?? {}, "mode")).toBe(false);
  } finally {
    bar.restore();
  }
});

test("the level and Auto-review chosen before Enter go with the run, and the mode ends with its conversation", async () => {
  const bar = openBar();
  try {
    await flush();
    await chooseLevel(bar, "Deep");
    await bar.user.click(screen.getByRole("button", { name: /Approvals/u }));
    await bar.user.click(screen.getByRole("radio", { name: /^Auto-review/u }));
    await flush();
    await startRun(bar);
    expect(started(bar)[0]).toEqual(
      expect.objectContaining({ level: "deep", mode: "auto_review" })
    );
    expect(screen.getByTestId("run-controls").textContent).toContain("Approvals: Auto-review");
    box().focus();
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(screen.getByTestId("run-controls").textContent).toContain("Approvals: Ask");
    await startRun(bar, "set DEMO-16 to P2");
    const next = started(bar)[1];
    expect(next).toEqual(expect.objectContaining({ level: "deep" }));
    expect(Object.hasOwn(next ?? {}, "mode")).toBe(false);
  } finally {
    bar.restore();
  }
});

test("a run stopped at its level's step limit says so, and Continue carries on at the level chosen then", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "stopped", stop_reason: STEP_STOP });
    await give(bar, "run-1", "end", { offers: ["continue"], state: "stopped" });
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    expect(end.textContent).toContain("Stopped at Standard's step limit");
    await chooseLevel(bar, "Fast");
    await bar.user.click(within(end).getByRole("button", { name: "Continue" }));
    await flush();
    expect(started(bar)).toHaveLength(2);
    expect(started(bar)[1]).toEqual(expect.objectContaining({ continues: "run-1", level: "fast" }));
  } finally {
    bar.restore();
  }
});

test("a run no server took up after its server stopped says so and offers Continue", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "stopped", stop_reason: LOST_STOP });
    await give(bar, "run-1", "end", { offers: ["continue"], state: "stopped" });
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    expect(end.textContent).toContain(
      "Stopped: the server working on it stopped, and no other server took it up"
    );
    await bar.user.click(within(end).getByRole("button", { name: "Continue" }));
    await flush();
    expect(started(bar)).toHaveLength(2);
    expect(started(bar)[1]).toEqual(
      expect.objectContaining({ continues: "run-1", level: "standard" })
    );
  } finally {
    bar.restore();
  }
});

test("a run whose model did not answer in time says so as a stop of its own and offers Continue", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "stopped", stop_reason: TIME_STOP });
    await give(bar, "run-1", "end", { offers: ["continue"], state: "stopped" });
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    expect(end.textContent).toContain("Stopped: the model did not answer in time");
    expect(end.textContent).not.toContain("kept what it did");
    await bar.user.click(within(end).getByRole("button", { name: "Continue" }));
    await flush();
    expect(started(bar)[1]).toEqual(
      expect.objectContaining({ continues: "run-1", level: "standard" })
    );
  } finally {
    bar.restore();
  }
});

test("words typed after a Stop that came before the run was made carry on at the level chosen", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  const held = Promise.withResolvers<void>();
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    await held.promise;
    return starts(body);
  });
  try {
    await flush();
    await chooseLevel(bar, "Deep");
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Stop" }));
    await flush();
    held.resolve();
    await flush();
    await tick(300, 50);
    await typeWords(bar, "set DEMO-16 to P2 as well");
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    const last = started(bar).at(-1);
    expect(last).toEqual(expect.objectContaining({ continues: "run-1", level: "deep" }));
  } finally {
    held.resolve();
    bar.restore();
  }
});
