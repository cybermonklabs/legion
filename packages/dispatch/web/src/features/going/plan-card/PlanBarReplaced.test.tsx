import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { realClock } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  ASKED,
  type Bar,
  flush,
  give,
  openBar,
  planSeen,
  runOf,
  runView,
  showPlan,
  startRun,
  threeRows,
  typeWords,
  writes,
} from "./plan-bar-fixture";
import { changePlan, planRow } from "./plan-fixture";
import type { PlanRow } from "./run-api";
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

const PLAIN_STOP = { state: "stopped" };
const REPLACING_STOP = { reason: "superseded", state: "stopped" };

function stopsOf(bar: Bar, run: string): readonly unknown[] {
  return writes(bar, "PUT", `/api/v2/going-runs/${run}/state`);
}

function earlierTurn(run: string): HTMLElement {
  const found = document.querySelector(`[data-plan-earlier="${run}"]`);
  if (!(found instanceof HTMLElement)) throw new Error(`no earlier turn ${run}`);
  return found;
}

function readsReplaced(turn: HTMLElement): void {
  expect(turn.hasAttribute("data-plan-replaced")).toBe(true);
  expect(within(turn).getByText("Replaced")).toBeDefined();
  expect(turn.textContent).not.toContain("Stopped");
  expect(within(turn).queryByRole("button", { name: /Approve|Try again|Continue/u })).toBeNull();
}

async function sendWords(bar: Bar, words: string): Promise<void> {
  await typeWords(bar, words);
  await bar.user.keyboard("{Enter}");
  await flush();
}

test("words on a waiting plan stop it as replaced, and the plan stays above the new one as Replaced", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await sendWords(bar, "and tell nobody");
    expect(stopsOf(bar, "run-1")).toEqual([REPLACING_STOP]);
    await showPlan(bar, changePlan(threeRows, { run: "run-2" }), "run-2");
    const old = earlierTurn("run-1");
    readsReplaced(old);
    expect(old.querySelector("h2")?.textContent).toBe(ASKED);
    const heading = screen.getByTestId("plan-run").querySelector("[data-plan-turn]");
    expect(heading?.querySelector("h2")?.textContent).toBe(ASKED);
    expect(heading?.querySelector("[data-plan-corrections]")?.textContent).toBe("and tell nobody");
  } finally {
    bar.restore();
  }
});

test("a replaced plan is no second region named Plan, and its rows read Not made, not Waiting", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await sendWords(bar, "make it P0 instead");
    await showPlan(bar, changePlan(threeRows, { run: "run-2" }), "run-2");
    expect(screen.getAllByRole("region", { name: /plan/iu })).toHaveLength(1);
    const old = earlierTurn("run-1");
    readsReplaced(old);
    const marks = [...old.querySelectorAll("[data-plan-row]")].map((one) =>
      one.getAttribute("data-plan-mark")
    );
    expect(marks.length).toBeGreaterThan(0);
    expect(marks.filter((mark) => mark !== "rejected")).toEqual([]);
    expect(old.textContent).toContain("Not made");
    expect(old.textContent).not.toContain("Waiting");
  } finally {
    bar.restore();
  }
});

test("a correction whose waiting plan the next correction replaces reads Replaced, with no words of a stop and no Try again", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await sendWords(bar, "and tell nobody");
    await showPlan(bar, changePlan(threeRows, { run: "run-2" }), "run-2");
    await sendWords(bar, "and DEMO-16 too");
    expect(stopsOf(bar, "run-2")).toEqual([REPLACING_STOP]);
    await showPlan(bar, changePlan(threeRows, { run: "run-3" }), "run-3");
    readsReplaced(earlierTurn("run-1"));
    readsReplaced(earlierTurn("run-2"));
  } finally {
    bar.restore();
  }
});

test("a server that stops a replaced run as a plain stop still shows it as Replaced", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/state", () => {
    const stopped = {
      ...runOf(bar, "run-1"),
      state: "stopped" as const,
      stop_reason: "STOPPED: its person stopped it",
    };
    bar.runs.set("run-1", stopped);
    return stopped;
  });
  try {
    await planSeen(bar);
    await sendWords(bar, "and tell nobody");
    await showPlan(bar, changePlan(threeRows, { run: "run-2" }), "run-2");
    readsReplaced(earlierTurn("run-1"));
  } finally {
    bar.restore();
  }
});

test("Stop and Escape stop a run as a plain stop, and nothing calls it replaced", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await bar.user.click(screen.getByRole("button", { name: "Stop" }));
    await flush();
    expect(stopsOf(bar, "run-1")).toEqual([PLAIN_STOP]);
    expect(document.querySelector("[data-plan-replaced]")).toBeNull();
    await sendWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(stopsOf(bar, "run-2")).toEqual([PLAIN_STOP]);
    expect(document.querySelector("[data-plan-replaced]")).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a run that made a change before new words stopped it keeps its Undo, and is not called replaced", async () => {
  const bar = openBar();
  const rows: PlanRow[] = [planRow(0), planRow(1, { issue: "DEMO-16", item: "DEMO-16" })];
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(
      rows.map((row) => ({ ...row, state: "approved" as const })),
      { state: "approved" }
    )
  );
  bar.answers.set("PUT /api/v2/going-runs/run-1/state", () => {
    const ended = {
      ...runOf(bar, "run-1"),
      state: "stopped" as const,
      stop_reason: "SUPERSEDED: its person's next message replaced it",
      undoable: true,
    };
    bar.runs.set("run-1", ended);
    return ended;
  });
  try {
    await planSeen(bar, changePlan(rows));
    await bar.user.click(screen.getByRole("button", { name: "Approve 2 changes" }));
    await flush();
    await showPlan(
      bar,
      changePlan([{ ...planRow(0), state: "done" }, rows[1] as PlanRow], { version: "v2" })
    );
    await sendWords(bar, "and DEMO-17 too");
    const old = earlierTurn("run-1");
    expect(old.hasAttribute("data-plan-replaced")).toBe(false);
    expect(within(old).getByRole("button", { name: "Undo" })).toBeDefined();
    const heading = screen.getByTestId("plan-run").querySelector("[data-plan-turn]");
    expect(heading?.querySelector("h2")?.textContent).toBe("and DEMO-17 too");
  } finally {
    bar.restore();
  }
});

test("a stopped turn whose words ended inside a mark draws them closed, with no raw marks", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", {
      text: "It waits for an answer about **how the column order is",
    });
    await bar.user.click(screen.getByRole("button", { name: "Stop" }));
    await flush();
    const words = runView().querySelector<HTMLElement>("[data-plan-words]");
    expect(words?.textContent).toContain("It waits for an answer about how the column order is");
    expect(words?.textContent).not.toContain("**");
    expect(words?.querySelector("strong")?.textContent).toBe("how the column order is");
  } finally {
    bar.restore();
  }
});
