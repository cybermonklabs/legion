import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { act, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  ASKED,
  type Bar,
  flush,
  give,
  openBar,
  runOf,
  runView,
  startRun,
  writes,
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

function started(bar: Bar): readonly Readonly<Record<string, unknown>>[] {
  return writes(bar, "POST", "/api/v2/going-runs") as readonly Readonly<Record<string, unknown>>[];
}

async function press(button: HTMLElement): Promise<void> {
  await act(async () => button.click());
  await flush();
  await tick(300, 50);
}

async function stoppedAt(bar: Bar, reason: string): Promise<HTMLElement> {
  await startRun(bar);
  bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "stopped", stop_reason: reason });
  await give(bar, "run-1", "end", { offers: [], state: "stopped" });
  const end = runView().querySelector<HTMLElement>("[data-plan-end]");
  if (end === null) throw new Error("the stopped run says nothing");
  return end;
}

test("Retry under an answer asks the same words again as the conversation's next turn", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "reply", { text: "Two are open." });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    const actions = runView().querySelector<HTMLElement>("[data-run-foot-actions]");
    if (actions === null) throw new Error("the answer has no actions");
    await press(within(actions).getByRole("button", { name: "Retry" }));
    expect(started(bar).at(-1)).toEqual(
      expect.objectContaining({ continues: "run-1", words: ASKED })
    );
  } finally {
    bar.restore();
  }
});

test("a run stopped at its level's bound ends quiet, and Continue in Deep continues it at Deep", async () => {
  const bar = openBar();
  try {
    const end = await stoppedAt(bar, "CALL_BUDGET: the run made the model calls of its level");
    expect(end.getAttribute("data-plan-end")).toBe("bound");
    await press(within(end).getByRole("button", { name: "Continue in Deep" }));
    expect(started(bar).at(-1)).toEqual(
      expect.objectContaining({ continues: "run-1", level: "deep", words: ASKED })
    );
  } finally {
    bar.restore();
  }
});

test("Continue after a bound stop keeps the run's level", async () => {
  const bar = openBar();
  try {
    const end = await stoppedAt(bar, "CALL_BUDGET: the run made the model calls of its level");
    await press(within(end).getByRole("button", { name: "Continue" }));
    expect(started(bar).at(-1)).toEqual(
      expect.objectContaining({ continues: "run-1", level: "standard", words: ASKED })
    );
  } finally {
    bar.restore();
  }
});

test("a run the person stopped is no bound stop and offers no Continue in Deep", async () => {
  const bar = openBar();
  try {
    const end = await stoppedAt(bar, "STOPPED: its person stopped it");
    expect(end.getAttribute("data-plan-end")).not.toBe("bound");
    expect(within(end).queryByRole("button", { name: "Continue in Deep" })).toBeNull();
  } finally {
    bar.restore();
  }
});
