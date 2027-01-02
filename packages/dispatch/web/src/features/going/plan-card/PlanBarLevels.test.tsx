import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";
import { realClock, tick } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { askOpenRun } from "../open-ask";
import { panelState, resetPanel } from "../panel/panel-store";
import {
  ASKED,
  answered,
  astrolabe,
  type Bar,
  box,
  flush,
  give,
  openBar,
  runOf,
  runView,
  startRun,
  typeWords,
  wordsOf,
} from "./plan-bar-fixture";
import { changeRun } from "./plan-fixture";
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

function approvals(): string {
  return screen.getByTestId("run-controls").querySelector("[data-run-mode]")?.textContent ?? "";
}

async function chooseMode(bar: Bar, mode: "Ask" | "Auto-review"): Promise<void> {
  await bar.user.click(screen.getByRole("button", { name: /Approvals/u }));
  await bar.user.click(screen.getByRole("radio", { name: new RegExp(`^${mode}`, "u") }));
  await flush();
}

test("a run asks at Standard in the mode the person saved, which the control shows and the start sends", async () => {
  const bar = openBar({ approvalMode: () => Promise.resolve({ mode: "auto_review" }) });
  try {
    await flush();
    expect(approvals()).toBe("Approvals: Auto-review");
    await startRun(bar);
    expect(started(bar)[0]).toEqual(
      expect.objectContaining({ level: "standard", mode: "auto_review" })
    );
    expect(approvals()).toBe("Approvals: Auto-review");
  } finally {
    bar.restore();
  }
});

test("Ask chosen over a saved Auto-review goes with the run", async () => {
  const bar = openBar({ approvalMode: () => Promise.resolve({ mode: "auto_review" }) });
  try {
    await flush();
    await chooseMode(bar, "Ask");
    expect(approvals()).toBe("Approvals: Ask");
    await startRun(bar);
    expect(started(bar)[0]).toEqual(expect.objectContaining({ mode: "ask" }));
  } finally {
    bar.restore();
  }
});

test("a question the bar hands to the panel carries the mode its control shows", async () => {
  for (const chosen of [undefined, "Ask"] as const) {
    const bar = openBar({
      approvalMode: () => Promise.resolve({ mode: "auto_review" }),
      asks: true,
      hits: [astrolabe],
    });
    try {
      await flush();
      if (chosen !== undefined) await chooseMode(bar, chosen);
      await bar.user.click(box());
      await bar.user.paste("what is left of the astrolabe history");
      await flush();
      expect(box()).toHaveAttribute("aria-activedescendant", "search-option-ask");
      await bar.user.keyboard("{Enter}");
      await flush();
      expect(started(bar)).toEqual([]);
      expect(panelState().taking).toMatchObject({
        kind: "ask",
        mode: chosen === undefined ? "auto_review" : "ask",
      });
    } finally {
      resetPanel();
      bar.restore();
    }
  }
});

test("while the saved mode is still read the control claims no mode, and a start then sends none and shows the run's", async () => {
  const bar = openBar({ approvalMode: () => new Promise(() => undefined) });
  try {
    bar.answers.set("POST /api/v2/going-runs", (body) => {
      const made = changeRun({ id: "run-1", mode: "auto_review", words: wordsOf(body) });
      bar.runs.set("run-1", made);
      return made;
    });
    await flush();
    expect(approvals()).toBe("Approvals: reading your setting…");
    await startRun(bar);
    expect(Object.hasOwn(started(bar)[0] ?? {}, "mode")).toBe(false);
    expect(approvals()).toBe("Approvals: Auto-review");
  } finally {
    bar.restore();
  }
});

test("a saved mode that cannot be read is said in words, never as Ask, and a start sends no mode", async () => {
  const bar = openBar({
    approvalMode: () => Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" })),
  });
  try {
    await flush();
    expect(approvals()).toBe("Approvals: your setting could not be read");
    await startRun(bar);
    expect(Object.hasOwn(started(bar)[0] ?? {}, "mode")).toBe(false);
    expect(approvals()).toBe("Approvals: Ask");
  } finally {
    bar.restore();
  }
});

test("the bar reads the saved mode only once it knows that its agent can change things", async () => {
  let reads = 0;
  const approvalMode = () => {
    reads += 1;
    return Promise.resolve({ mode: "ask" as const });
  };
  const off = openBar({ approvalMode, canChange: false });
  try {
    await flush();
    await typeWords(off, ASKED);
    expect(reads).toBe(0);
  } finally {
    off.restore();
  }
  let known: () => void = () => undefined;
  const later = openBar({
    approvalMode,
    capabilityAfter: new Promise<void>((resolve) => {
      known = resolve;
    }),
  });
  try {
    await flush();
    expect(reads).toBe(0);
    known();
    await flush();
    expect(reads).toBe(1);
    await typeWords(later, ASKED);
    expect(approvals()).toBe("Approvals: Ask");
  } finally {
    later.restore();
  }
});

test("the level and Auto-review chosen before Enter go with the run, and the mode ends with its conversation", async () => {
  const bar = openBar();
  try {
    await flush();
    await chooseLevel(bar, "Deep");
    await chooseMode(bar, "Auto-review");
    await startRun(bar);
    expect(started(bar)[0]).toEqual(
      expect.objectContaining({ level: "deep", mode: "auto_review" })
    );
    expect(approvals()).toBe("Approvals: Auto-review");
    box().focus();
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(approvals()).toBe("Approvals: Ask");
    await startRun(bar, "set DEMO-16 to P2");
    expect(started(bar)[1]).toEqual(expect.objectContaining({ level: "deep", mode: "ask" }));
  } finally {
    bar.restore();
  }
});

test("a kept conversation opened after Auto-review was chosen in another shows and sends its own mode", async () => {
  const bar = openBar();
  const first = "set DEMO-9 to P2";
  try {
    await startRun(bar, first);
    await answered(bar, "run-1", "DEMO-9 is P2 already.");
    bar.reopen();
    await flush();
    await chooseMode(bar, "Auto-review");
    await startRun(bar, ASKED);
    await answered(bar, "run-2", "Two are open.");
    expect(approvals()).toBe("Approvals: Auto-review");
    act(() => {
      askOpenRun("run-1", "bar");
    });
    await flush();
    expect(document.querySelector("[data-plan-head] h2")?.textContent).toBe(first);
    expect(approvals()).toBe("Approvals: Ask");
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    expect(started(bar).at(-1)).toEqual(
      expect.objectContaining({ continues: "run-1", mode: "ask" })
    );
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

test("a Continue that Dispatch refuses because a newer run carries the conversation on is not sent again as a fresh request", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "stopped", stop_reason: STEP_STOP });
    await give(bar, "run-1", "end", { offers: ["continue"], state: "stopped" });
    bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
      if (Reflect.get(body as object, "continues") === "run-1") {
        throw new ApiError(409, {
          code: "GOING_RUN_NOT_LATEST",
          error: "continue the conversation from its newest run",
        });
      }
      return starts(body);
    });
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    await bar.user.click(within(end).getByRole("button", { name: "Continue" }));
    await flush();
    await tick(300, 50);
    expect(started(bar)).toHaveLength(2);
    expect(runView().querySelector("[data-plan-end]")?.textContent).toContain(
      "A newer run already carries this conversation on. Open it from History."
    );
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
