import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import * as rum from "../../../lib/rum";
import { TIMING_MARK } from "../../../lib/timing-contract";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { userPreferenceStorageKey } from "../../shell/userPreference";
import { changePlan, planRow } from "../plan-card/plan-fixture";
import { takeTiming } from "../plan-card/RunTiming";
import {
  ASKER,
  answered,
  flush,
  give,
  openShell,
  panel,
  planned,
  runsStarted,
  type Shell,
  searchBox,
  typeInBar,
} from "./panel-fixture";

const QUESTION = "what is open on DEMO-1";

const CARD_KEY = userPreferenceStorageKey(ASKER, "search.answer-card");

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  window.localStorage.removeItem(CARD_KEY);
});

function bar(): HTMLElement | null {
  return screen.queryByRole("dialog", { name: "Search" });
}

async function startInTheBar(shell: Shell, words: string): Promise<void> {
  await typeInBar(shell, words);
  await shell.user.keyboard("{Enter}");
  await flush();
}

test("Enter on Ask closes the bar and runs the question in the panel", async () => {
  const shell = openShell();
  try {
    await typeInBar(shell, QUESTION);
    expect(screen.getByRole("option", { name: /^Ask: /u })).toBeTruthy();
    await shell.user.keyboard("{Enter}");
    await flush();
    expect(shell.onBarClose).toHaveBeenCalled();
    expect(bar()).toBeNull();
    expect(within(panel()).getByTestId("plan-run")).toBeTruthy();
    expect(runsStarted(shell)).toEqual([
      {
        context: {
          block: "",
          issue: "DEMO-1",
          issues: [],
          path: "/issues/DEMO-1",
          project: "DEMO",
          session: "",
        },
        level: "standard",
        line: "ask",
        words: QUESTION,
      },
    ]);
  } finally {
    shell.restore();
  }
});

test("words that find nothing and ask for no change go to the panel on Enter", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "draft a polite reply to the vendor");
    expect(bar()).toBeNull();
    expect(within(panel()).getByTestId("plan-run").textContent).toContain(
      "draft a polite reply to the vendor"
    );
    const asked = runsStarted(shell).map((one) => (one as { line: string; words: string }).line);
    expect(asked).toEqual(["ask"]);
  } finally {
    shell.restore();
  }
});

test("Enter on Ask times the panel's run from that Enter", async () => {
  const clock = { now: 5_000 };
  const now = spyOn(performance, "now").mockImplementation(() => clock.now);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const shell = openShell();
  try {
    await typeInBar(shell, QUESTION);
    await shell.user.keyboard("{Enter}");
    await flush();
    clock.now = 6_200;
    await give(shell, "run-1", "text", { text: "Two are open." });
    clock.now = 7_000;
    await answered(shell, "run-1", "Two are open.");
    expect(
      mark.mock.calls
        .filter(
          ([name, context]) =>
            name === TIMING_MARK.modelAid &&
            context !== undefined &&
            "aid" in context &&
            context.aid === "bar-run"
        )
        .map(([, context]) => context)
    ).toEqual([{ aid: "bar-run", first_word_ms: 1_200, outcome: "shown", whole_ms: 2_000 }]);
  } finally {
    shell.restore();
    now.mockRestore();
    mark.mockRestore();
  }
});

test("Enter on a change still plans in the bar, not in the panel", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    expect(bar()).not.toBeNull();
    expect(screen.queryByTestId("going-side-panel")).toBeNull();
    expect(runsStarted(shell).map((one) => Reflect.get(one as object, "line"))).toEqual(["do"]);
  } finally {
    shell.restore();
  }
});

test("Open in panel on the answer card closes the bar and runs the question at the side", async () => {
  window.localStorage.setItem(CARD_KEY, "on");
  const shell = openShell();
  try {
    await typeInBar(shell, QUESTION);
    await tick(800, 50);
    const open = await screen.findByRole("button", { name: "Open in panel" });
    await shell.user.click(open);
    await flush();
    expect(bar()).toBeNull();
    expect(within(panel()).getByTestId("plan-run")).toBeTruthy();
    expect(runsStarted(shell).map((one) => Reflect.get(one as object, "line"))).toEqual(["ask"]);
  } finally {
    shell.restore();
  }
});

test("Keep at the side moves the bar's open conversation to the panel and stops no run", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await give(shell, "run-1", "call", { label: "Reading DEMO-15" });
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    expect(bar()).toBeNull();
    expect(within(panel()).getByTestId("plan-run").textContent).toContain("set DEMO-15 to P1");
    expect(shell.sent.filter((one) => one.method === "PUT")).toEqual([]);
  } finally {
    shell.restore();
  }
});

test("Keep at the side carries the change request's timing, so its plan in the panel is timed from the press", async () => {
  const clock = { now: 5_000 };
  const now = spyOn(performance, "now").mockImplementation(() => clock.now);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    clock.now = 6_400;
    await planned(shell, "run-1", changePlan([planRow(0)], { run: "run-1" }));
    expect(within(panel()).getByTestId("plan-run")).toBeTruthy();
    expect(
      mark.mock.calls
        .filter(([name]) => name === TIMING_MARK.modelAid)
        .map(([, context]) => context)
        .filter(
          (context) =>
            context !== undefined &&
            "aid" in context &&
            (context.aid === "bar-plan" || context.aid === "bar-run")
        )
    ).toEqual([{ aid: "bar-plan", first_word_ms: 1_400, outcome: "shown", whole_ms: 1_400 }]);
  } finally {
    shell.restore();
    now.mockRestore();
    mark.mockRestore();
  }
});

test("a change request kept at the side whose panel closes before its plan ends abandoned", async () => {
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    expect(within(panel()).getByTestId("plan-run")).toBeTruthy();
    await shell.user.click(within(panel()).getByRole("button", { name: "Close the panel" }));
    await flush();
    expect(
      mark.mock.calls
        .filter(([name]) => name === TIMING_MARK.modelAid)
        .map(([, context]) => context)
        .filter(
          (context) =>
            context !== undefined &&
            "aid" in context &&
            (context.aid === "bar-plan" || context.aid === "bar-run")
        )
    ).toEqual([{ aid: "bar-plan", outcome: "abandoned" }]);
  } finally {
    shell.restore();
    mark.mockRestore();
  }
});

test("a change request kept at the side while the panel shows another run ends abandoned when the panel closes", async () => {
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    await shell.user.click(screen.getByRole("button", { name: "Open the bar" }));
    await flush();
    await startInTheBar(shell, "set DEMO-16 to P2");
    expect(runsStarted(shell)).toHaveLength(2);
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    await shell.user.click(within(panel()).getByRole("button", { name: "Close the panel" }));
    await flush();
    expect(
      mark.mock.calls
        .filter(([name]) => name === TIMING_MARK.modelAid)
        .map(([, context]) => context)
        .filter(
          (context) =>
            context !== undefined &&
            "aid" in context &&
            (context.aid === "bar-plan" || context.aid === "bar-run")
        )
    ).toEqual([
      { aid: "bar-plan", outcome: "abandoned" },
      { aid: "bar-plan", outcome: "abandoned" },
    ]);
    expect(takeTiming("run-2")).toBeUndefined();
  } finally {
    shell.restore();
    mark.mockRestore();
  }
});

test("a pending run kept at the side, opened in the bar and kept at the side again, keeps its timing", async () => {
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const marks = () =>
    mark.mock.calls
      .filter(([name]) => name === TIMING_MARK.modelAid)
      .map(([, context]) => context)
      .filter(
        (context) =>
          context !== undefined &&
          "aid" in context &&
          (context.aid === "bar-plan" || context.aid === "bar-run")
      );
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    await shell.user.click(screen.getByRole("button", { name: "Open the bar" }));
    await flush();
    await startInTheBar(shell, "set DEMO-16 to P2");
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    await shell.user.click(screen.getByRole("button", { name: "Open the bar" }));
    await flush();
    const kept = within(bar() ?? document.body)
      .getAllByTestId("kept-run")
      .find((line) => line.textContent?.includes("set DEMO-16 to P2"));
    if (kept === undefined) throw new Error("the bar lists no kept line for the second run");
    await shell.user.click(within(kept).getByRole("button", { name: "Open" }));
    await flush();
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    expect(marks()).toEqual([]);
    await shell.user.click(within(panel()).getByRole("button", { name: "Close the panel" }));
    await flush();
    expect(marks()).toEqual([
      { aid: "bar-plan", outcome: "abandoned" },
      { aid: "bar-plan", outcome: "abandoned" },
    ]);
  } finally {
    shell.restore();
    mark.mockRestore();
  }
});

test("Ctrl-Shift-K keeps the bar's open conversation at the side", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await shell.user.keyboard("{Control>}{Shift>}k{/Shift}{/Control}");
    await flush();
    expect(bar()).toBeNull();
    expect(within(panel()).getByTestId("plan-run").textContent).toContain("set DEMO-15 to P1");
  } finally {
    shell.restore();
  }
});

test("Ctrl-Shift-K with no conversation open leaves the bar as it is", async () => {
  const shell = openShell();
  try {
    await typeInBar(shell, QUESTION);
    await shell.user.keyboard("{Control>}{Shift>}k{/Shift}{/Control}");
    await flush();
    expect(bar()).not.toBeNull();
    expect(screen.queryByTestId("going-side-panel")).toBeNull();
    expect(searchBox().value).toBe(QUESTION);
  } finally {
    shell.restore();
  }
});
