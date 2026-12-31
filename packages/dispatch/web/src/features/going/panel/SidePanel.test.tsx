import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
import * as rum from "../../../lib/rum";
import { TIMING_MARK } from "../../../lib/timing-contract";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { markdownWorkerThreshold } from "../../refs/markdown-worker-threshold";
import { installFakeParseWorker, restoreParseWorker } from "../../refs/parse-worker-fixture";
import { changePlan, changeRun, planRow } from "../plan-card/plan-fixture";
import { takeTiming } from "../plan-card/RunTiming";
import type { ChangeRun } from "../plan-card/run-api";
import type { RunLevel } from "../RunControls";
import {
  ASKER,
  answered,
  flush,
  give,
  giveTogether,
  openShell,
  panel,
  panelBox,
  planned,
  runsStarted,
} from "./panel-fixture";
import { askInPanel, closePanel, keepAtSide, newConversation, panelState } from "./panel-store";

const CONTEXT = {
  block: "",
  issue: "DEMO-1",
  issues: [],
  path: "/issues/DEMO-1",
  project: "DEMO",
  session: "",
};

const ASKED = "what is open on DEMO-1";

/** Words long enough that the Markdown worker parses them and the page shows the raw text first. */
const longWords = (lead: string) =>
  `${lead}\n\n${"- x\n".repeat(Math.ceil(markdownWorkerThreshold / 4) + 50)}`;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
});

async function askAtTheSide(words = ASKED, level?: RunLevel): Promise<void> {
  await flush();
  act(() =>
    askInPanel({
      level,
      line: "ask",
      place: { context: CONTEXT, scope: undefined },
      pressedAt: 0,
      words,
    })
  );
  await flush();
}

test("a question given to the panel runs once as an Ask and shows the conversation", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    expect(runsStarted(shell)).toEqual([
      { context: CONTEXT, level: "standard", line: "ask", words: ASKED },
    ]);
    expect(within(panel()).getByTestId("plan-run")).toBeTruthy();
    expect(panel().textContent).toContain(ASKED);
  } finally {
    shell.restore();
  }
});

test("a second question given to the panel while it shows the first opens the second's run", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await askAtTheSide("what is open on DEMO-2");
    expect(runsStarted(shell)).toEqual([
      { context: CONTEXT, level: "standard", line: "ask", words: ASKED },
      { context: CONTEXT, level: "standard", line: "ask", words: "what is open on DEMO-2" },
    ]);
    expect(panel().querySelector("h2")?.textContent).toBe("what is open on DEMO-2");
    expect(panel().textContent).not.toContain("Two are open.");
  } finally {
    shell.restore();
  }
});

function watchTiming() {
  const clock = { now: 1_000 };
  const now = spyOn(performance, "now").mockImplementation(() => clock.now);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  return {
    clock,
    marks: () =>
      mark.mock.calls
        .filter(([name]) => name === TIMING_MARK.modelAid)
        .map(([, context]) => context),
    restore: () => {
      now.mockRestore();
      mark.mockRestore();
    },
  };
}

async function askedAt(pressedAt: number): Promise<void> {
  await flush();
  act(() => askInPanel({ line: "ask", place: { context: CONTEXT, scope: undefined }, pressedAt, words: ASKED }));
  await flush();
}

function ended(shell: Shell, run: string, change: Partial<ChangeRun>): void {
  shell.runs.set(run, {
    ...(shell.runs.get(run) as ChangeRun),
    finished_at: "2026-12-28T20:00:10Z",
    ...change,
  });
}

test("an Ask the bar gives the panel sends one bar-run action, timed from the press", async () => {
  const watch = watchTiming();
  const shell = openShell();
  try {
    await askedAt(1_000);
    watch.clock.now = 1_400;
    await give(shell, "run-1", "call", { label: "Read DEMO-1" });
    watch.clock.now = 2_100;
    await give(shell, "run-1", "text", { text: "Two are open." });
    expect(watch.marks()).toEqual([]);
    watch.clock.now = 3_000;
    await answered(shell, "run-1", "Two are open.");
    expect(watch.marks()).toEqual([
      {
        aid: "bar-run",
        first_step_ms: 400,
        first_word_ms: 1_100,
        outcome: "shown",
        whole_ms: 2_000,
      },
    ]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

test("blank words the stream sends first are not an Ask's first word", async () => {
  const watch = watchTiming();
  const shell = openShell();
  try {
    await askedAt(1_000);
    watch.clock.now = 1_500;
    await give(shell, "run-1", "text", { text: "\n\n" });
    watch.clock.now = 2_100;
    await give(shell, "run-1", "text", { text: "Two are open." });
    watch.clock.now = 3_000;
    await answered(shell, "run-1", "Two are open.");
    expect(watch.marks()).toEqual([
      { aid: "bar-run", first_word_ms: 1_100, outcome: "shown", whole_ms: 2_000 },
    ]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

test("an Ask whose run reads done before its answer arrives sends nothing until the answer shows", async () => {
  const watch = watchTiming();
  const shell = openShell();
  try {
    await askedAt(1_000);
    watch.clock.now = 1_500;
    await give(shell, "run-1", "call", { label: "Read DEMO-1" });
    ended(shell, "run-1", { state: "done" });
    await give(shell, "run-1", "row", {});
    expect(watch.marks()).toEqual([]);
    watch.clock.now = 2_500;
    await give(shell, "run-1", "reply", { text: "Two are open." });
    expect(watch.marks()).toEqual([
      {
        aid: "bar-run",
        first_step_ms: 500,
        first_word_ms: 1_500,
        outcome: "shown",
        whole_ms: 1_500,
      },
    ]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

test("an Ask whose run ends done with no words sends one bar-run action, failed, once its end is read", async () => {
  const watch = watchTiming();
  const shell = openShell();
  try {
    await askedAt(1_000);
    ended(shell, "run-1", { state: "done" });
    await give(shell, "run-1", "row", {});
    expect(watch.marks()).toEqual([]);
    await give(shell, "run-1", "end", { reason: "", state: "done" });
    expect(watch.marks()).toEqual([{ aid: "bar-run", outcome: "failed" }]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

for (const together of [false, true]) {
  test(`an Ask whose run ends done after words that a plan was to follow is whole when its end is read${together ? ", with its end in the same read" : ""}`, async () => {
    const watch = watchTiming();
    const shell = openShell();
    // biome-ignore lint/suspicious/noThenProperty: the reply frame's field that says a plan follows, never a thenable
    const reply = { text: "Two are open.", then: "plan" };
    try {
      await askedAt(1_000);
      watch.clock.now = 2_000;
      if (together) {
        ended(shell, "run-1", { state: "done" });
        await giveTogether(shell, "run-1", [
          ["reply", reply],
          ["end", { reason: "", state: "done" }],
        ]);
      } else {
        await give(shell, "run-1", "reply", reply);
        expect(within(panel()).getByTestId("plan-run").textContent).toContain("Two are open.");
        expect(watch.marks()).toEqual([]);
        watch.clock.now = 3_000;
        ended(shell, "run-1", { state: "done" });
        await give(shell, "run-1", "end", { reason: "", state: "done" });
      }
      expect(within(panel()).getByTestId("plan-run").textContent).toContain("Two are open.");
      expect(watch.marks()).toEqual([
        {
          aid: "bar-run",
          first_word_ms: 1_000,
          outcome: "shown",
          whole_ms: together ? 1_000 : 2_000,
        },
      ]);
    } finally {
      shell.restore();
      watch.restore();
    }
  });
}

test("an Ask whose end is read before its run reads done is whole when its end was read", async () => {
  const watch = watchTiming();
  const shell = openShell();
  const held = Promise.withResolvers<void>();
  try {
    await askedAt(1_000);
    watch.clock.now = 2_000;
    // biome-ignore lint/suspicious/noThenProperty: the reply frame's field that says a plan follows, never a thenable
    await give(shell, "run-1", "reply", { text: "Two are open.", then: "plan" });
    watch.clock.now = 3_000;
    shell.readHold.current = held.promise;
    ended(shell, "run-1", { state: "done" });
    await give(shell, "run-1", "end", { reason: "", state: "done" });
    expect(watch.marks()).toEqual([]);
    watch.clock.now = 5_000;
    shell.readHold.current = undefined;
    await act(async () => held.resolve());
    await flush();
    expect(watch.marks()).toEqual([
      { aid: "bar-run", first_word_ms: 1_000, outcome: "shown", whole_ms: 2_000 },
    ]);
  } finally {
    held.resolve();
    shell.restore();
    watch.restore();
  }
});

test("an Ask's first word is timed when the panel shows it, not when it arrives", async () => {
  const watch = watchTiming();
  const shell = openShell();
  try {
    await askedAt(1_000);
    watch.clock.now = 2_000;
    await give(shell, "run-1", "reply", { text: "Two are open." });
    expect(watch.marks()).toEqual([]);
    watch.clock.now = 3_000;
    ended(shell, "run-1", { state: "done" });
    await give(shell, "run-1", "end", { reason: "", state: "done" });
    expect(watch.marks()).toEqual([
      { aid: "bar-run", first_word_ms: 2_000, outcome: "shown", whole_ms: 2_000 },
    ]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

test("an Ask that fails in the panel sends one bar-run action, failed", async () => {
  const watch = watchTiming();
  const shell = openShell();
  try {
    await askedAt(1_000);
    ended(shell, "run-1", { state: "failed", stop_reason: "CALL_FAILED" });
    await give(shell, "run-1", "end", { reason: "CALL_FAILED", state: "failed" });
    expect(watch.marks()).toEqual([{ aid: "bar-run", outcome: "failed" }]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

test("an Ask whose panel closes before its run starts ends abandoned, and its run opened again times nothing", async () => {
  const watch = watchTiming();
  const shell = openShell();
  let release = () => {};
  shell.startHold.current = new Promise<void>((resolve) => {
    release = resolve;
  });
  try {
    await askedAt(1_000);
    act(() => closePanel());
    await flush();
    expect(watch.marks()).toEqual([{ aid: "bar-run", outcome: "abandoned" }]);
    act(() => release());
    await flush();
    expect(watch.marks()).toEqual([{ aid: "bar-run", outcome: "abandoned" }]);
    expect(takeTiming("run-1")).toBeUndefined();
    act(() =>
      keepAtSide({
        draft: "",
        id: "run-1",
        login: ASKER,
        place: { context: CONTEXT, scope: undefined },
        typed: ASKED,
      })
    );
    await flush();
    watch.clock.now = 9_000;
    await answered(shell, "run-1", "Two are open.");
    expect(within(panel()).getByTestId("plan-run").textContent).toContain("Two are open.");
    expect(watch.marks()).toEqual([{ aid: "bar-run", outcome: "abandoned" }]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

test("an Ask the panel cannot start sends bar-run failed, and Try again is timed from its own press", async () => {
  const watch = watchTiming();
  const shell = openShell();
  const away = Promise.reject(
    new ApiError(503, { code: "UNAVAILABLE", error: "the database is away" })
  );
  away.catch(() => {});
  shell.startHold.current = away;
  try {
    await askedAt(1_000);
    expect(watch.marks()).toEqual([{ aid: "bar-run", outcome: "failed" }]);
    shell.startHold.current = undefined;
    watch.clock.now = 4_000;
    await shell.user.click(within(panel()).getByRole("button", { name: "Try again" }));
    await flush();
    watch.clock.now = 5_000;
    await answered(shell, "run-1", "Two are open.");
    expect(watch.marks()).toEqual([
      { aid: "bar-run", outcome: "failed" },
      { aid: "bar-run", first_word_ms: 1_000, outcome: "shown", whole_ms: 1_000 },
    ]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

test("an Ask whose panel closes before its start fails records only abandoned", async () => {
  const watch = watchTiming();
  const shell = openShell();
  let refuse = () => {};
  const away = new Promise<void>((_, reject) => {
    refuse = () =>
      reject(new ApiError(503, { code: "UNAVAILABLE", error: "the database is away" }));
  });
  away.catch(() => {});
  shell.startHold.current = away;
  try {
    await askedAt(1_000);
    act(() => closePanel());
    await flush();
    act(() => refuse());
    await flush();
    expect(watch.marks()).toEqual([{ aid: "bar-run", outcome: "abandoned" }]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

test("an Ask whose first step and answer show in one paint records its first step", async () => {
  const watch = watchTiming();
  const shell = openShell();
  try {
    await askedAt(1_000);
    ended(shell, "run-1", { state: "done" });
    await give(shell, "run-1", "row", {});
    watch.clock.now = 1_800;
    await giveTogether(shell, "run-1", [
      ["call", { label: "Read DEMO-1" }],
      ["reply", { text: "Two are open." }],
    ]);
    expect(watch.marks()).toEqual([
      {
        aid: "bar-run",
        first_step_ms: 800,
        first_word_ms: 800,
        outcome: "shown",
        whole_ms: 800,
      },
    ]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

test("an Ask's first word shown as raw text while the parser works is timed when it shows", async () => {
  const worker = installFakeParseWorker();
  const watch = watchTiming();
  const shell = openShell();
  try {
    await askedAt(1_000);
    watch.clock.now = 2_000;
    await give(shell, "run-1", "text", { text: longWords("Two are open.") });
    await worker.waitForRequests(1);
    expect(within(panel()).getByTestId("plan-run").textContent).toContain("Two are open.");
    watch.clock.now = 3_000;
    await answered(shell, "run-1", "Two are open.");
    expect(watch.marks()).toEqual([
      { aid: "bar-run", first_word_ms: 1_000, outcome: "shown", whole_ms: 2_000 },
    ]);
  } finally {
    shell.restore();
    watch.restore();
    restoreParseWorker();
  }
});

test("an Ask's whole final answer shown as raw text while the parser works ends its timing when it shows", async () => {
  const worker = installFakeParseWorker();
  const watch = watchTiming();
  const shell = openShell();
  try {
    await askedAt(1_000);
    watch.clock.now = 2_000;
    await answered(shell, "run-1", longWords("Two are open."));
    await worker.waitForRequests(1);
    expect(within(panel()).getByTestId("plan-run").textContent).toContain("Two are open.");
    expect(watch.marks()).toEqual([
      { aid: "bar-run", first_word_ms: 1_000, outcome: "shown", whole_ms: 1_000 },
    ]);
  } finally {
    shell.restore();
    watch.restore();
    restoreParseWorker();
  }
});

test("an Ask in React's StrictMode, which mounts each effect twice, is timed once", async () => {
  const watch = watchTiming();
  const shell = openShell({ strict: true });
  try {
    await askedAt(1_000);
    watch.clock.now = 2_000;
    await answered(shell, "run-1", "Two are open.");
    expect(watch.marks()).toEqual([
      { aid: "bar-run", first_word_ms: 1_000, outcome: "shown", whole_ms: 1_000 },
    ]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

test("an Ask that a new conversation replaces before its run starts ends abandoned", async () => {
  const watch = watchTiming();
  const shell = openShell();
  let release = () => {};
  shell.startHold.current = new Promise<void>((resolve) => {
    release = resolve;
  });
  try {
    await askedAt(1_000);
    act(() => newConversation());
    await flush();
    expect(panelState().open).toBe(true);
    expect(watch.marks()).toEqual([{ aid: "bar-run", outcome: "abandoned" }]);
    act(() => release());
    await flush();
    expect(watch.marks()).toEqual([{ aid: "bar-run", outcome: "abandoned" }]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

test("an Ask the panel started but never showed ends abandoned when the panel closes", async () => {
  const watch = watchTiming();
  const shell = openShell();
  try {
    await askedAt(1_000);
    watch.clock.now = 2_000;
    await answered(shell, "run-1", "Two are open.");
    act(() =>
      askInPanel({ line: "ask", place: { context: CONTEXT, scope: undefined }, pressedAt: 2_500, words: "what is late" })
    );
    await flush();
    act(() => closePanel());
    await flush();
    expect(watch.marks()).toEqual([
      { aid: "bar-run", first_word_ms: 1_000, outcome: "shown", whole_ms: 1_000 },
      { aid: "bar-run", outcome: "abandoned" },
    ]);
  } finally {
    shell.restore();
    watch.restore();
  }
});

test("the panel shows the answer with a link to the item it used", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    const link = within(panel()).getByRole("link", { name: /DEMO-7/u });
    expect(link.getAttribute("href")).toContain("DEMO-7");
  } finally {
    shell.restore();
  }
});

test("the panel shows a table between two paragraphs of the answer", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(
      shell,
      "run-1",
      "Three are open in Core, and two of them wait for a reviewer.\n\n| Issue | State | Priority |\n| --- | --- | --- |\n| DEMO-7 | In review | P1 |\n\nDEMO-7 is the oldest of the three."
    );
    expect(within(panel()).getAllByRole("table").length).toBe(1);
    expect(within(panel()).getAllByRole("row").length).toBe(2);
  } finally {
    shell.restore();
  }
});

test("the panel shows a table in the answer as a table", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "| Issue | Open |\n| --- | --- |\n| DEMO-7 | yes |");
    expect(within(panel()).getAllByRole("table").length).toBe(1);
  } finally {
    shell.restore();
  }
});

test("the panel shows the plan of a follow-up that asks for a change", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(panelBox());
    await shell.user.paste("set DEMO-15 to P1");
    await shell.user.keyboard("{Enter}");
    await flush();
    await planned(shell, "run-2", changePlan([planRow(0)], { run: "run-2" }));
    expect(within(panel()).getByRole("region", { name: "Plan" })).toBeTruthy();
    expect(runsStarted(shell).length).toBe(2);
  } finally {
    shell.restore();
  }
});

test("a question the bar hands over at Deep runs at Deep, and so does its follow-up", async () => {
  const shell = openShell();
  try {
    await askAtTheSide(ASKED, "deep");
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(panelBox());
    await shell.user.paste("and which waits longest");
    await shell.user.keyboard("{Enter}");
    await flush();
    const levels = runsStarted(shell).map((one) => (one as { level?: string }).level);
    expect(levels).toEqual(["deep", "deep"]);
  } finally {
    shell.restore();
  }
});

test("a control widens the panel to the whole content area and another docks it back", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    expect(panel().getAttribute("data-width")).toBe("side");
    await shell.user.click(screen.getByRole("button", { name: "Widen to the whole page" }));
    expect(panel().getAttribute("data-width")).toBe("wide");
    expect(panelState().width).toBe("wide");
    await shell.user.click(screen.getByRole("button", { name: "Dock at the side" }));
    expect(panel().getAttribute("data-width")).toBe("side");
  } finally {
    shell.restore();
  }
});

test("widening keeps the conversation and the words not yet sent", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(panelBox());
    await shell.user.paste("a follow-up not sent");
    await shell.user.click(screen.getByRole("button", { name: "Widen to the whole page" }));
    expect(panelBox().value).toBe("a follow-up not sent");
    expect(panel().textContent).toContain("Two are open.");
  } finally {
    shell.restore();
  }
});

test("the panel is no modal dialog, so the page beside it stays usable", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    expect(panel().getAttribute("aria-modal")).toBeNull();
    const field = screen.getByRole("textbox", { name: "A field on the page" });
    await shell.user.click(field);
    expect(document.activeElement).toBe(field);
  } finally {
    shell.restore();
  }
});

test("a link in the answer opens its item in the page and the panel keeps the conversation", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    await shell.user.click(within(panel()).getByRole("link", { name: /DEMO-7/u }));
    await flush();
    expect(screen.getByTestId("page").textContent).toContain("DEMO-7");
    expect(panel().textContent).toContain("Two are open");
  } finally {
    shell.restore();
  }
});

test("the next question from the panel uses the page the person opened from it", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    await shell.user.click(within(panel()).getByRole("link", { name: /DEMO-7/u }));
    await flush();
    await shell.user.click(panelBox());
    await shell.user.paste("what holds this up");
    await shell.user.keyboard("{Enter}");
    await flush();
    const second = runsStarted(shell).at(-1) as { context: { issue: string; path: string } };
    expect(second.context.issue).toBe("DEMO-7");
    expect(second.context.path).toBe("/issues/DEMO-7");
  } finally {
    shell.restore();
  }
});

test("Close leaves the page with no panel", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await shell.user.click(screen.getByRole("button", { name: "Close the panel" }));
    expect(screen.queryByTestId("going-side-panel")).toBeNull();
  } finally {
    shell.restore();
  }
});

test("New leaves the conversation and asks for the next question", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(screen.getByRole("button", { name: "New conversation" }));
    expect(panel().textContent).not.toContain("Two are open.");
    expect(screen.queryByTestId("going-side-panel")).not.toBeNull();
  } finally {
    shell.restore();
  }
});

test("a new conversation takes a first question typed in the panel's box", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(screen.getByRole("button", { name: "New conversation" }));
    expect(panel().textContent).not.toContain("Asking…");
    await shell.user.click(panelBox());
    await shell.user.paste("what waits on DEMO-3");
    expect(panelBox().value).toBe("what waits on DEMO-3");
    await shell.user.keyboard("{Enter}");
    await flush();
    const asked = runsStarted(shell).at(-1) as {
      context: { issue: string };
      level: string;
      line: string;
      words: string;
    };
    expect(runsStarted(shell).length).toBe(2);
    expect([asked.context.issue, asked.level, asked.line, asked.words]).toEqual([
      "DEMO-1",
      "standard",
      "do",
      "what waits on DEMO-3",
    ]);
    expect(within(panel()).getByTestId("plan-run").textContent).toContain("what waits on DEMO-3");
    expect(panelBox().value).toBe("");
  } finally {
    shell.restore();
  }
});

test("Shift+Enter in a new conversation's box makes a new line and sends nothing", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await shell.user.click(screen.getByRole("button", { name: "New conversation" }));
    await shell.user.click(panelBox());
    await shell.user.keyboard("first line{Shift>}{Enter}{/Shift}second line");
    await flush();
    expect(panelBox().value).toBe("first line\nsecond line");
    expect(runsStarted(shell).length).toBe(1);
  } finally {
    shell.restore();
  }
});

test("a conversation continued from History shows its earlier turns, and a follow-up continues its newest", async () => {
  const shell = openShell();
  try {
    await flush();
    shell.runs.set(
      "run-1",
      changeRun({ id: "run-1", line: "ask", state: "done", words: "what is open on DEMO-1" })
    );
    shell.runs.set(
      "run-2",
      changeRun({ id: "run-2", line: "ask", state: "done", words: "and which waits longest" })
    );
    act(() =>
      keepAtSide({
        draft: "",
        earlier: ["run-1"],
        id: "run-2",
        login: ASKER,
        place: { context: CONTEXT, scope: undefined },
        typed: "and which waits longest",
      })
    );
    await flush();
    const earlier = panel().querySelector('[data-plan-earlier="run-1"]');
    expect(earlier?.textContent).toContain("what is open on DEMO-1");
    expect(within(panel()).getByTestId("plan-run").textContent).toContain(
      "and which waits longest"
    );
    await shell.user.click(panelBox());
    await shell.user.paste("who holds it");
    await shell.user.keyboard("{Enter}");
    await flush();
    expect((runsStarted(shell).at(-1) as { continues?: string }).continues).toBe("run-2");
  } finally {
    shell.restore();
  }
});

test("the panel shows the level beside its box, and a follow-up runs at the level picked there", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    const level = within(within(panel()).getByRole("group", { name: "Level" }));
    expect(level.getByRole("button", { name: "Standard" }).getAttribute("aria-pressed")).toBe(
      "true"
    );
    await shell.user.click(level.getByRole("button", { name: "Deep" }));
    await shell.user.click(panelBox());
    await shell.user.paste("and which waits longest");
    await shell.user.keyboard("{Enter}");
    await flush();
    expect((runsStarted(shell).at(-1) as { level?: string }).level).toBe("deep");
  } finally {
    shell.restore();
  }
});

test("the panel's box grows with its words where the browser cannot size it to its text", async () => {
  const shell = openShell();
  const css = Object.getOwnPropertyDescriptor(globalThis, "CSS");
  Object.defineProperty(globalThis, "CSS", {
    configurable: true,
    value: { supports: () => false },
    writable: true,
  });
  try {
    await askAtTheSide();
    const box = panelBox();
    Object.defineProperty(box, "scrollHeight", { configurable: true, get: () => 96 });
    await shell.user.click(box);
    await shell.user.keyboard("one{Shift>}{Enter}{/Shift}two{Shift>}{Enter}{/Shift}three");
    expect(box.style.height).toBe("98px");
  } finally {
    if (css === undefined) Reflect.deleteProperty(globalThis, "CSS");
    else Object.defineProperty(globalThis, "CSS", css);
    shell.restore();
  }
});

test("the panel's head links to History", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    const link = within(panel()).getByRole("link", { name: "History" });
    expect(link.getAttribute("href")).toBe("/command-bar");
  } finally {
    shell.restore();
  }
});
