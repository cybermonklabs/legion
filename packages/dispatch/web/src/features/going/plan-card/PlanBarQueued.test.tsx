import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  type Bar,
  box,
  flush,
  give,
  openBar,
  runOf,
  showPlan,
  startRun,
  threeRows,
  typeWords,
  writes,
} from "./plan-bar-fixture";
import { changePlan } from "./plan-fixture";
import { resetKeptRun } from "./run-store";
import { PLAN_READ_MS } from "./useRun";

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

const WAITS = "Sends when this run ends";

function started(bar: Bar): readonly Readonly<Record<string, unknown>>[] {
  return bar.sent
    .filter((one) => one.method === "POST" && one.path === "/api/v2/going-runs")
    .map((one) => one.body as Readonly<Record<string, unknown>>);
}

function bubble(): HTMLElement | null {
  return document.querySelector<HTMLElement>("[data-queued-words]");
}

async function sendWords(bar: Bar, words: string): Promise<void> {
  await typeWords(bar, words);
  await bar.user.keyboard("{Enter}");
  await flush();
}

test("words typed while a run works wait in a grey bubble, and nothing stops the run", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "call", { label: "Read DEMO-15" });
    await sendWords(bar, "and DEMO-16 too");
    await sendWords(bar, "and DEMO-17");
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toEqual([]);
    expect(started(bar)).toHaveLength(1);
    expect(box().value).toBe("");
    expect(bubble()?.textContent).toContain("and DEMO-16 too\nand DEMO-17");
    expect(bubble()?.textContent).toContain(WAITS);
  } finally {
    bar.restore();
  }
});

test("the waiting words revise the plan the run ends with", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await sendWords(bar, "and DEMO-16 too");
    await showPlan(bar, changePlan(threeRows));
    await flush();
    const next = started(bar)[1];
    expect(next?.words).toBe("and DEMO-16 too");
    expect(next?.continues).toBe("run-1");
    expect(next?.line).toBe("do");
    expect(bubble()).toBeNull();
  } finally {
    bar.restore();
  }
});

test("words typed in the box while the waiting words wait stay there when the waiting words go out", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await sendWords(bar, "and DEMO-16 too");
    await typeWords(bar, "and DEMO-17");
    await showPlan(bar, changePlan(threeRows));
    await flush();
    expect(started(bar)[1]?.words).toBe("and DEMO-16 too");
    expect(box().value).toBe("and DEMO-17");
  } finally {
    bar.restore();
  }
});

test("the waiting words are the next turn when the run ends with an answer", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await sendWords(bar, "and who owns it?");
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), reply: "Ana owns DEMO-15.", state: "done" });
    await give(bar, "run-1", "reply", { text: "Ana owns DEMO-15." });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    await flush();
    expect(started(bar).map((one) => [one.words, one.continues])).toEqual([
      [expect.any(String), undefined],
      ["and who owns it?", "run-1"],
    ]);
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toEqual([]);
    expect(bubble()).toBeNull();
  } finally {
    bar.restore();
  }
});

test("the bubble's × takes the waiting words back into the box, and the run's end sends nothing", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await sendWords(bar, "and DEMO-16 too");
    await bar.user.click(screen.getByRole("button", { name: "Do not send these words" }));
    await flush();
    expect(bubble()).toBeNull();
    expect(box().value).toBe("and DEMO-16 too");
    await showPlan(bar, changePlan(threeRows));
    await flush();
    expect(started(bar)).toHaveLength(1);
  } finally {
    bar.restore();
  }
});

test("Stop sends the waiting words as the next turn", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await sendWords(bar, "and DEMO-16 too");
    const stop = screen.getByRole("button", { name: "Stop" });
    await act(async () => stop.click());
    await flush();
    await tick(300, 50);
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toHaveLength(1);
    expect(started(bar).map((one) => [one.words, one.continues])).toEqual([
      [expect.any(String), undefined],
      ["and DEMO-16 too", "run-1"],
    ]);
    expect(bubble()).toBeNull();
  } finally {
    bar.restore();
  }
});

test("Esc in the empty box stops the run, sends nothing, and puts the waiting words back in the box", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await sendWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Escape}");
    await flush();
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toHaveLength(1);
    expect(started(bar)).toHaveLength(1);
    expect(bubble()).toBeNull();
    expect(box().value).toBe("and DEMO-16 too");
  } finally {
    bar.restore();
  }
});

test("New while words wait sends nothing, and the waiting words wait in order in the old conversation's box", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await sendWords(bar, "and DEMO-16 too");
    await sendWords(bar, "and DEMO-17");
    await typeWords(bar, "and DEMO-18");
    expect(bubble()?.textContent).toContain("and DEMO-16 too\nand DEMO-17");
    await bar.user.click(screen.getByRole("button", { name: "New conversation" }));
    await flush();
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), reply: "Ana owns DEMO-15.", state: "done" });
    await tick(PLAN_READ_MS * 3, 100);
    expect(started(bar)).toHaveLength(1);
    await bar.user.click(
      within(screen.getByTestId("kept-run")).getByRole("button", { name: "Open" })
    );
    await flush();
    await tick(PLAN_READ_MS * 3, 100);
    expect(box().value).toBe("and DEMO-16 too\nand DEMO-17\nand DEMO-18");
    expect(bubble()).toBeNull();
    expect(started(bar)).toHaveLength(1);
  } finally {
    bar.restore();
  }
});
