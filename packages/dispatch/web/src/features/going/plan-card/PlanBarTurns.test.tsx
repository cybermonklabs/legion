import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { onlineManager } from "@tanstack/react-query";
import { act, screen, within } from "@testing-library/react";
import { realClock, tick } from "../../../__tests__/fake-clock";
import { ApiError, api } from "../../../api/client";
import { clockWords } from "../../../lib/clock-words";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  ASKED,
  answered,
  type Bar,
  box,
  flush,
  give,
  openBar,
  planFoot,
  planRowElement,
  planSeen,
  runOf,
  runView,
  showPlan,
  startRun,
  statusNow,
  threeRows,
  ticks,
  typeWords,
  wordsOf,
  writes,
} from "./plan-bar-fixture";
import { changePlan, changeRun, planRow } from "./plan-fixture";
import type { ChangeRun, PlanRow, RunContext } from "./run-api";
import { keptChoices, resetKeptRun } from "./run-store";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  onlineManager.setOnline(true);
  realClock();
  resetKeptRun();
});

const REVIEW = "/api/v2/going-runs/run-1/plan-review";
const LOST = "Lost the connection to Dispatch. Trying again…";
const NEW_TITLE = "Title of the new issue in row 2";
const QUESTION = "Which of the two footnote issues do you mean?";

function started(bar: Bar): readonly unknown[] {
  return bar.sent
    .filter((one) => one.method === "POST" && one.path === "/api/v2/going-runs")
    .map((one) => one.body);
}

function stateOf(run: string): string {
  return `/api/v2/going-runs/${run}/state`;
}

function stopButton(): HTMLElement | null {
  return screen.queryByRole("button", { name: "Stop" });
}

function keptLines(): HTMLElement[] {
  return screen.queryAllByTestId("kept-run");
}

function stoppedOf(bar: Bar, run: string): ChangeRun {
  const stopped = { ...runOf(bar, run), state: "stopped" as const };
  bar.runs.set(run, stopped);
  return stopped;
}

function landed(rows: readonly PlanRow[]): PlanRow[] {
  return rows.map((row) => ({ ...row, state: "done" as const }));
}

async function approve(bar: Bar): Promise<void> {
  bar.answers.set(`PUT ${REVIEW}`, () =>
    changePlan(
      threeRows.map((row) => ({ ...row, state: "approved" as const })),
      { state: "approved" }
    )
  );
  await planSeen(bar);
  await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
  await flush();
}

async function madeThree(bar: Bar): Promise<void> {
  await approve(bar);
  bar.runs.set("run-1", {
    ...runOf(bar, "run-1"),
    plan: changePlan(landed(threeRows), { state: "done" }),
    state: "done",
    undoable: true,
  });
  await give(bar, "run-1", "end", { offers: [], state: "done" });
}

async function openKept(bar: Bar, at = 0): Promise<void> {
  const line = keptLines()[at];
  if (line === undefined) throw new Error(`no kept line ${at}`);
  await bar.user.click(within(line).getByRole("button", { name: "Open" }));
  await flush();
}

test("Making the changes holds until a read says the run ended, and the run is read again meanwhile", async () => {
  const bar = openBar();
  try {
    await approve(bar);
    expect(planFoot().textContent).toContain("Making the changes");
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(planFoot().textContent).toContain("Making the changes");
    expect(runView().textContent).not.toContain("Made 0");
    const before = bar.reads.length;
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(landed(threeRows), { state: "done" }),
      state: "done",
    });
    await tick(1000, 100);
    expect(bar.reads.length).toBeGreaterThan(before);
    expect(planFoot().textContent).toContain("Made 3 changes");
  } finally {
    bar.restore();
  }
});

test("an end that comes while the first read is out is read again once that read is back", async () => {
  const bar = openBar();
  const first = Promise.withResolvers<void>();
  try {
    bar.readHold.current = first.promise;
    await startRun(bar);
    expect(bar.reads).toEqual(["run-1"]);
    expect(stopButton()).not.toBeNull();
    void first.promise.then(() => {
      bar.readHold.current = undefined;
      bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    await act(async () => first.resolve());
    await flush();
    await tick(300, 50);
    expect(bar.reads).toEqual(["run-1", "run-1"]);
    expect(stopButton()).toBeNull();
  } finally {
    first.resolve();
    bar.restore();
  }
});

test("after an approval the plan cannot be approved again while the run is read", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    bar.readHold.current = new Promise(() => undefined);
    bar.answers.set(`PUT ${REVIEW}`, () =>
      changePlan(
        threeRows.map((row) => ({ ...row, state: "approved" as const })),
        { state: "approved" }
      )
    );
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(screen.queryByRole("button", { name: "Approve 3 changes" })).toBeNull();
    expect(planFoot().textContent).toContain("Making the changes");
  } finally {
    bar.restore();
  }
});

test("a browser that goes offline says the connection was lost until it is back", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await act(async () => {
      window.dispatchEvent(new Event("offline"));
    });
    await flush();
    expect(runView().textContent).toContain(LOST);
    await act(async () => {
      window.dispatchEvent(new Event("online"));
    });
    await flush();
    expect(runView().textContent).not.toContain(LOST);
  } finally {
    bar.restore();
  }
});

test("a waiting run whose plan Dispatch can no longer show says so, and Start over stops it and asks again", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "waiting" });
    await give(bar, "run-1", "plan", { plan: 1, state: "waiting" });
    expect(runView().textContent).toContain("Dispatch can no longer show this plan");
    expect(runView().textContent).not.toContain("Thinking…");
    await bar.user.click(screen.getByRole("button", { name: "Start over" }));
    await flush();
    expect(writes(bar, "PUT", stateOf("run-1"))).toEqual([
      { reason: "superseded", state: "stopped" },
    ]);
    expect(started(bar).map(wordsOf)).toEqual([ASKED, ASKED]);
  } finally {
    bar.restore();
  }
});

test("Stop stands in the box while the run plans, stops it in place, and is sent again when Dispatch does not answer", async () => {
  const bar = openBar();
  let stops = 0;
  bar.answers.set(`PUT ${stateOf("run-1")}`, () => {
    stops += 1;
    if (stops === 1) throw new TypeError("Failed to fetch");
    return stoppedOf(bar, "run-1");
  });
  try {
    await startRun(bar);
    const stop = stopButton();
    if (stop === null) throw new Error("no Stop while the run plans");
    await bar.user.click(stop);
    await flush();
    expect(writes(bar, "PUT", stateOf("run-1"))).toEqual([
      { state: "stopped" },
      { state: "stopped" },
    ]);
    expect(runView().textContent).toContain(ASKED);
    expect(stopButton()).toBeNull();
    expect(document.activeElement).toBe(box());
  } finally {
    bar.restore();
  }
});

test("Stop stands in the box while the changes are made, not while the plan waits, and keeps what was made", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    expect(stopButton()).toBeNull();
    bar.answers.set(`PUT ${REVIEW}`, () =>
      changePlan(
        threeRows.map((row) => ({ ...row, state: "approved" as const })),
        { state: "approved" }
      )
    );
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    const stop = stopButton();
    if (stop === null) throw new Error("no Stop while the changes are made");
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        [
          { ...planRow(0), state: "done" },
          ...threeRows.slice(1).map((row) => ({ ...row, state: "approved" as const })),
        ],
        { state: "approved" }
      ),
    });
    await bar.user.click(stop);
    await flush();
    expect(writes(bar, "PUT", stateOf("run-1"))).toEqual([{ state: "stopped" }]);
    expect(planFoot().textContent).toContain("Made 1 of");
  } finally {
    bar.restore();
  }
});

test("on a plan the box is named for what Enter does there", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    expect(screen.getByRole("combobox", { name: "Say what to change" })).toBe(box());
    expect(screen.queryByRole("combobox", { name: "Search" })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("every waiting run of the tab keeps a line, three at most and then a press for the rest", async () => {
  const bar = openBar();
  try {
    for (const issue of [11, 12, 13, 14]) {
      const run = `run-${issue - 10}`;
      await startRun(bar, `set DEMO-${issue} to P1`);
      await showPlan(bar, changePlan(threeRows), run);
      bar.reopen();
      await flush();
    }
    expect(keptLines().map((line) => line.textContent)).toEqual([
      expect.stringContaining("“set DEMO-14 to P1”"),
      expect.stringContaining("“set DEMO-13 to P1”"),
      expect.stringContaining("“set DEMO-12 to P1”"),
    ]);
    await bar.user.click(screen.getByRole("button", { name: "and 1 more" }));
    await flush();
    expect(keptLines()).toHaveLength(4);
    await openKept(bar, 3);
    expect(runView().textContent).toContain("set DEMO-11 to P1");
  } finally {
    bar.restore();
  }
});

test("an applied plan's title gives the time its run ended, in the turn and as an earlier turn", async () => {
  const bar = openBar();
  const finished = "2026-12-28T20:00:10Z";
  const at = `Applied 3 changes · ${clockWords(Date.parse(finished))}`;
  try {
    await approve(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      finished_at: finished,
      plan: changePlan(landed(threeRows), { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(runView().querySelector("[data-plan-header]")?.textContent).toBe(at);
    await typeWords(bar, "and set DEMO-16 to P2");
    await bar.user.keyboard("{Enter}");
    await flush();
    const earlier = runView().querySelector<HTMLElement>("[data-plan-earlier]");
    if (earlier === null) throw new Error("the earlier result is not above the new turn");
    await bar.user.click(within(earlier).getByRole("button", { name: /Applied 3 changes/u }));
    expect(earlier.querySelector("[data-plan-header]")?.textContent).toBe(at);
  } finally {
    bar.restore();
  }
});

test("a run whose sign-in ended while it made the changes says so in its status, with what it made", async () => {
  const bar = openBar();
  try {
    await approve(bar);
    const rows = threeRows.map((row, at) => ({
      ...row,
      state: at === 0 ? ("done" as const) : ("approved" as const),
    }));
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(rows, { state: "approved" }),
      state: "stopped",
      stop_reason: "SESSION_ENDED: the person this run acts for signed out",
    });
    await give(bar, "run-1", "end", { offers: [], state: "stopped" });
    expect(statusNow().textContent).toBe(
      "Stopped because your sign-in ended. Made 1 of 3 changes."
    );
  } finally {
    bar.restore();
  }
});

test("a follow-up after Made 3 changes keeps that result and its Undo above the new turn", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => ({ lines: [], run: "run-1" }));
  try {
    await madeThree(bar);
    await typeWords(bar, "and set DEMO-16 to P2");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(started(bar)).toHaveLength(2);
    expect(started(bar)[1]).toEqual(expect.objectContaining({ continues: "run-1" }));
    const earlier = runView().querySelector<HTMLElement>("[data-plan-earlier]");
    if (earlier === null) throw new Error("the earlier result is not above the new turn");
    expect(earlier.querySelector("[data-plan-folded]")?.textContent).toContain("Applied 3 changes");
    expect(within(earlier).getByRole("status").textContent).toBe("");
    bar.reopen();
    await flush();
    expect(keptLines().map((line) => line.textContent)).toEqual([
      expect.stringContaining("“and set DEMO-16 to P2”"),
      expect.stringContaining(`Made 3 changes: “${ASKED}”`),
    ]);
    await openKept(bar, 1);
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/reversal")).toHaveLength(1);
  } finally {
    bar.restore();
  }
});

test("an earlier turn keeps the answer it gave above its plan", async () => {
  const bar = openBar();
  const answered = "DEMO-15 holds the parser work.";
  const beforePlan: unknown = JSON.parse(`{"text":${JSON.stringify(answered)},"then":"plan"}`);
  bar.answers.set(`PUT ${REVIEW}`, () =>
    changePlan(
      threeRows.map((row) => ({ ...row, state: "approved" as const })),
      { state: "approved" }
    )
  );
  try {
    await startRun(bar);
    await give(bar, "run-1", "reply", beforePlan);
    await showPlan(bar, changePlan(threeRows));
    await tick(700, 100);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(landed(threeRows), { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    await typeWords(bar, "and set DEMO-16 to P2");
    await bar.user.keyboard("{Enter}");
    await flush();
    await give(bar, "run-1", "reply", beforePlan);
    const earlier = runView().querySelector<HTMLElement>("[data-plan-earlier]");
    if (earlier === null) throw new Error("the earlier turn is not above the new turn");
    expect(earlier.querySelector("[data-plan-answer]")?.textContent).toContain(answered);
    expect(earlier.querySelector("[data-plan-folded]")?.textContent).toContain("Applied 3 changes");
  } finally {
    bar.restore();
  }
});

test("the spoken status gives an answer's words, not its markdown", async () => {
  const bar = openBar();
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "DEMO-15",
    project: "DEMO",
    status: "todo",
    title: "Export the board as CSV",
  });
  try {
    await startRun(bar);
    await give(bar, "run-1", "reply", { text: "[DEMO-15](dispatch://DEMO-15) holds the parser." });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    const spoken = within(runView()).getByRole("status").textContent ?? "";
    expect(spoken).toContain("DEMO-15");
    expect(spoken).toContain("holds the parser.");
    expect(spoken).not.toContain("](");
    expect(spoken).not.toContain("dispatch://");
  } finally {
    summary.mockRestore();
    bar.restore();
  }
});

test("Undo on an earlier result keeps the focus there and starts the new plan's 600 ms wait again", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => ({
    lines: threeRows.map((row) => ({
      fields: [{ field: "priority", ok: true, result: "undone" }],
      plan: 1,
      row: row.row,
    })),
    run: "run-1",
  }));
  try {
    await madeThree(bar);
    await typeWords(bar, "and set DEMO-16 to P2");
    await bar.user.keyboard("{Enter}");
    await flush();
    await showPlan(bar, changePlan([planRow(0)], { run: "run-2" }), "run-2");
    await tick(700, 100);
    const earlier = runView().querySelector<HTMLElement>("[data-plan-earlier]");
    if (earlier === null) throw new Error("the earlier result is not above the new turn");
    await act(async () => within(earlier).getByRole("button", { name: "Undo" }).focus());
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(earlier.contains(document.activeElement)).toBe(true);
    expect(within(earlier).getByRole("status").textContent).toBe("Undone");
    await bar.user.keyboard("{Enter}");
    await act(async () => box().focus());
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-2/plan-review")).toEqual([]);
    await tick(700, 100);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-2/plan-review")).toHaveLength(1);
  } finally {
    bar.restore();
  }
});

test("a person's own Stop before any change is drawn as a stop, not a failure, and offers Continue", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await bar.user.click(screen.getByRole("button", { name: "Stop" }));
    await flush();
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped run says nothing");
    expect(end.getAttribute("data-plan-end")).toBe("stopped");
    expect(end.className).not.toContain("bg-callout-danger");
    expect(end.querySelector("p")?.textContent).toBe("Stopped");
    expect(end.textContent).not.toContain("The plan you were reading is gone");
    expect(within(end).getByRole("button", { name: "Continue" })).toBeDefined();
  } finally {
    bar.restore();
  }
});

function endWords(): string | undefined {
  return runView().querySelector("[data-plan-end] p")?.textContent ?? undefined;
}

function stoppedRun(bar: Bar, plan: ChangeRun["plan"]): void {
  bar.runs.set("run-1", {
    ...runOf(bar, "run-1"),
    plan,
    state: "stopped",
    stop_reason: "STOPPED: its person stopped it",
    undoable: false,
  });
}

test("a person's Stop on a run whose plan Dispatch no longer shows says Stopped and nothing about changes", async () => {
  const bar = openBar();
  try {
    await approve(bar);
    expect(planFoot().textContent).toContain("Making the changes");
    stoppedRun(bar, undefined);
    await give(bar, "run-1", "end", { reason: "STOPPED", state: "stopped" });
    await tick(300, 50);
    expect(runView().querySelector("[data-plan-end]")?.getAttribute("data-plan-end")).toBe(
      "stopped"
    );
    expect(endWords()).toBe("Stopped");
  } finally {
    bar.restore();
  }
});

test("a person's Stop on a run whose shown plan made no change says nothing was changed", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    stoppedRun(bar, changePlan(threeRows));
    await give(bar, "run-1", "end", { reason: "STOPPED", state: "stopped" });
    await tick(300, 50);
    expect(endWords()).toBe("Stopped · nothing was changed");
  } finally {
    bar.restore();
  }
});

test("a correction stopped after the server named its run says the plan is gone too", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await typeWords(bar, "and set DEMO-16 to P2");
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    await bar.user.click(screen.getByRole("button", { name: "Stop" }));
    await flush();
    await tick(300, 50);
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped correction says nothing");
    expect(end.querySelector("p")?.textContent).toBe(
      "Stopped. The plan you were reading is gone: Continue asks for it again."
    );
  } finally {
    bar.restore();
  }
});

test("a Stop before the server has named the run keeps the card and offers Continue", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  const held = Promise.withResolvers<void>();
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    await held.promise;
    return starts(body);
  });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Stop" }));
    await flush();
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the card went away with the run that had no id yet");
    expect(end.getAttribute("data-plan-end")).toBe("stopped");
    expect(end.textContent).toContain("Stopping…");
    expect(end.textContent).not.toContain("nothing was changed");
    expect(within(end).getByRole("button", { name: "Continue" })).toBeDefined();
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
    held.resolve();
    await flush();
    await tick(300, 50);
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toHaveLength(1);
    expect(endWords()).toBe("Stopped · nothing was changed");
  } finally {
    held.resolve();
    bar.restore();
  }
});

const SENT_ROW_PLAN = changePlan([planRow(0, { state: "approved" })], { mode: "auto_review" });

const STOPPED_UNNAMED: readonly (readonly [
  string,
  Partial<ChangeRun>,
  Partial<ChangeRun> | undefined,
])[] = [
  ["the change it made", { undoable: true }, undefined],
  [
    "a change whose row was sent and had no outcome yet when the stop answered",
    { plan: SENT_ROW_PLAN },
    { plan: { ...SENT_ROW_PLAN, rows: [planRow(0, { state: "done" })] }, undoable: true },
  ],
];

for (const [whose, atStop, landed] of STOPPED_UNNAMED) {
  test(`a Stop before the server has named the run shows the run's own state once it is named, with ${whose}`, async () => {
    const bar = openBar();
    const starts = bar.answers.get("POST /api/v2/going-runs");
    if (starts === undefined) throw new Error("nothing starts a run in the fixture");
    const held = Promise.withResolvers<void>();
    bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
      await held.promise;
      const made = (await starts(body)) as ChangeRun;
      const changed = { ...made, ...atStop };
      bar.runs.set(made.id, changed);
      return changed;
    });
    try {
      await typeWords(bar, ASKED);
      await bar.user.keyboard("{Enter}");
      await flush();
      await bar.user.click(screen.getByRole("button", { name: "Stop" }));
      await flush();
      expect(endWords()).toBe("Stopping…");
      held.resolve();
      await flush();
      await tick(2000, 100);
      expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toHaveLength(1);
      if (landed !== undefined) {
        bar.runs.set("run-1", { ...runOf(bar, "run-1"), ...landed });
        await bar.readAll();
      }
      expect(runView().textContent).not.toContain("nothing was changed");
      expect(within(runView()).getByRole("button", { name: /^Undo/u })).toBeDefined();
    } finally {
      held.resolve();
      bar.restore();
    }
  });
}

test("a Stop before the server has named the run does not say nothing was changed while the run it stops may have made a change", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  const held = Promise.withResolvers<void>();
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    await held.promise;
    const made = (await starts(body)) as ChangeRun;
    const changed = { ...made, undoable: true };
    bar.runs.set(made.id, changed);
    return changed;
  });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Stop" }));
    await flush();
    expect(runView().textContent).not.toContain("nothing was changed");
  } finally {
    held.resolve();
    await flush();
    await tick(300, 50);
    bar.restore();
  }
});

async function stoppedBeforeItStarted(): Promise<{
  readonly bar: ReturnType<typeof openBar>;
  readonly release: () => void;
}> {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  const held = Promise.withResolvers<void>();
  await planSeen(bar);
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    await held.promise;
    return starts(body);
  });
  await typeWords(bar, "and set DEMO-16 to P2");
  await bar.user.keyboard("{Enter}");
  await flush();
  await bar.user.click(screen.getByRole("button", { name: "Stop" }));
  await flush();
  return { bar, release: () => held.resolve() };
}

test("words typed after a stop that beat the run id start the change again", async () => {
  const { bar, release } = await stoppedBeforeItStarted();
  try {
    await act(async () => release());
    await flush();
    await tick(300, 50);
    const before = writes(bar, "POST", "/api/v2/going-runs").length;
    await typeWords(bar, "set DEMO-15 to P3 instead");
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    expect(writes(bar, "POST", "/api/v2/going-runs")).toHaveLength(before + 1);
    expect(screen.queryByRole("button", { name: "Continue" })).toBeNull();
    const asking = runView().textContent ?? "";
    expect(asking).toContain("and set DEMO-16 to P2");
    expect(asking).toContain("set DEMO-15 to P3 instead");
  } finally {
    release();
    bar.restore();
  }
});

test("Continue after a stop that beat the run id carries on from the run the server made", async () => {
  const { bar, release } = await stoppedBeforeItStarted();
  try {
    await act(async () => release());
    await flush();
    await tick(300, 50);
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    await bar.user.click(within(end).getByRole("button", { name: "Continue" }));
    await flush();
    await tick(300, 50);
    const started = writes(bar, "POST", "/api/v2/going-runs");
    const last = started[started.length - 1];
    expect(Reflect.get(last as object, "continues")).toBe("run-2");
    expect(runView().querySelector("[data-plan-carried]")).toBeNull();
  } finally {
    release();
    bar.restore();
  }
});

test("a stopped correction says the plan is gone, and a stopped first request does not", async () => {
  const { bar, release } = await stoppedBeforeItStarted();
  try {
    await act(async () => release());
    await flush();
    await tick(300, 50);
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    expect(end?.textContent).toContain(
      "Stopped · nothing was changed. The plan you were reading is gone: Continue asks for it again."
    );
  } finally {
    release();
    bar.restore();
  }
});

test("Continue after a stopped first request starts the conversation again", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  const held = Promise.withResolvers<void>();
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    await held.promise;
    return starts(body);
  });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Stop" }));
    await flush();
    held.resolve();
    await flush();
    await tick(300, 50);
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    expect(end.textContent).toContain("Stopped · nothing was changed");
    expect(end.textContent).not.toContain("The plan you were reading is gone");
    await bar.user.click(within(end).getByRole("button", { name: "Continue" }));
    await flush();
    await tick(300, 50);
    const started = writes(bar, "POST", "/api/v2/going-runs");
    expect(Reflect.get(started[started.length - 1] as object, "continues")).toBeUndefined();
  } finally {
    held.resolve();
    bar.restore();
  }
});

test("Continue pressed before the server names the stopped run still carries the turns", async () => {
  const { bar, release } = await stoppedBeforeItStarted();
  try {
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    await bar.user.click(within(end).getByRole("button", { name: "Continue" }));
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs")).toHaveLength(2);
    release();
    await flush();
    await tick(600, 50);
    const started = writes(bar, "POST", "/api/v2/going-runs");
    expect(started).toHaveLength(3);
    expect(Reflect.get(started[2] as object, "continues")).toBe("run-2");
  } finally {
    release();
    bar.restore();
  }
});

test("Continue pressed while the stop is still in flight waits for it", async () => {
  const { bar, release } = await stoppedBeforeItStarted();
  const stopping = Promise.withResolvers<void>();
  try {
    bar.answers.set("PUT /api/v2/going-runs/run-2/state", async () => {
      await stopping.promise;
      return { ...runOf(bar, "run-2"), state: "stopped" as const };
    });
    release();
    await flush();
    await tick(300, 50);
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-2/state")).toHaveLength(1);
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    await bar.user.click(within(end).getByRole("button", { name: "Continue" }));
    await flush();
    await tick(300, 50);
    expect(writes(bar, "POST", "/api/v2/going-runs")).toHaveLength(2);
    stopping.resolve();
    await flush();
    await tick(600, 50);
    const started = writes(bar, "POST", "/api/v2/going-runs");
    expect(started).toHaveLength(3);
    expect(Reflect.get(started[2] as object, "continues")).toBe("run-2");
  } finally {
    stopping.resolve();
    release();
    bar.restore();
  }
});

function holdStop(bar: Bar, run: string): { readonly resolve: () => void } {
  const stopping = Promise.withResolvers<void>();
  bar.answers.set(`PUT /api/v2/going-runs/${run}/state`, async () => {
    await stopping.promise;
    const ended = {
      ...runOf(bar, run),
      state: "stopped" as const,
      stop_reason: "SUPERSEDED: its person's next message replaced it",
    };
    bar.runs.set(run, ended);
    return ended;
  });
  return stopping;
}

test("New while a correction waits for its plan's stop starts nothing later, and the correction waits in the old conversation's box", async () => {
  const bar = openBar();
  const stopping = holdStop(bar, "run-1");
  try {
    await planSeen(bar);
    await typeWords(bar, "only DEMO-16, not the others");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toHaveLength(1);
    await bar.user.click(screen.getByRole("button", { name: "New conversation" }));
    await flush();
    await act(async () => stopping.resolve());
    await flush();
    await tick(300, 50);
    expect(writes(bar, "POST", "/api/v2/going-runs")).toHaveLength(1);
    expect(screen.queryByTestId("plan-run")).toBeNull();
    await bar.user.click(
      within(screen.getByTestId("kept-run")).getByRole("button", { name: "Open" })
    );
    await flush();
    expect(box().value).toBe("only DEMO-16, not the others");
  } finally {
    stopping.resolve();
    bar.restore();
  }
});

test("a run that failed is drawn as a failure", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      state: "failed",
      stop_reason: "MODEL_UNAVAILABLE: the model did not answer",
    });
    await give(bar, "run-1", "end", { offers: [], state: "failed" });
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the failed run says nothing");
    expect(end.getAttribute("data-plan-end")).toBe("failed");
    expect(end.className).toContain("bg-callout-danger");
  } finally {
    bar.restore();
  }
});

test("a correction keeps the first request in the heading, with the correction below, also after the bar opens again", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await typeWords(bar, "and tell nobody");
    await bar.user.keyboard("{Enter}");
    await flush();
    await showPlan(bar, changePlan(threeRows, { run: "run-2" }), "run-2");
    const heading = () => {
      const found = runView().querySelector<HTMLElement>("[data-plan-turn]");
      if (found === null) throw new Error("the turn has no heading");
      return found;
    };
    expect(heading().querySelector("h2")?.textContent).toBe(ASKED);
    expect(heading().querySelector("[data-plan-corrections]")?.textContent).toBe("and tell nobody");
    bar.reopen();
    await flush();
    await openKept(bar);
    expect(heading().querySelector("h2")?.textContent).toBe(ASKED);
    expect(heading().querySelector("[data-plan-corrections]")?.textContent).toBe("and tell nobody");
  } finally {
    bar.restore();
  }
});

test("a correction carries unticked rows and an edited title to the same rows of the new plan", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    const [, , last] = ticks();
    if (last === undefined) throw new Error("the plan has no third tick");
    await bar.user.click(last);
    const title = within(runView()).getByRole("textbox", { name: NEW_TITLE });
    await bar.user.clear(title);
    await bar.user.type(title, "Parse all footnotes");
    await typeWords(bar, "and tell nobody");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "PUT", stateOf("run-1"))).toEqual([
      { reason: "superseded", state: "stopped" },
    ]);
    await showPlan(bar, changePlan(threeRows, { plan: 2 }), "run-2");
    expect(ticks().map((one) => one.getAttribute("aria-checked"))).toEqual([
      "true",
      "true",
      "false",
    ]);
    expect(
      within(runView()).getByRole<HTMLInputElement>("textbox", { name: NEW_TITLE }).value
    ).toBe("Parse all footnotes");
    expect(runView().querySelector("[data-plan-carried]")).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a correction whose new plan has no row for an unticked one says so in one line", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    const [, , last] = ticks();
    if (last === undefined) throw new Error("the plan has no third tick");
    await bar.user.click(last);
    await typeWords(bar, "and only DEMO-15 and DEMO-9");
    await bar.user.keyboard("{Enter}");
    await flush();
    await showPlan(
      bar,
      changePlan([planRow(0), planRow(1, { issue: "DEMO-9", item: "DEMO-9" })], { plan: 2 }),
      "run-2"
    );
    expect(ticks().map((one) => one.getAttribute("aria-checked"))).toEqual(["true", "true"]);
    const said = "Not kept: you had unticked “Move ‘Export the board as CSV’ DEMO-15”.";
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toBe(said);
    expect(statusNow().textContent).toContain(said);
  } finally {
    bar.restore();
  }
});

test("Approve on a plan whose only change is an issue's claim marks that row changed", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () =>
    changePlan(
      [planRow(0, { claim: { id: "ben@example.com", kind: "user" } }), ...threeRows.slice(1)],
      { version: "v2" }
    )
  );
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(planRowElement(0).textContent).toContain("Changed since the plan");
    expect(planRowElement(1).textContent).not.toContain("Changed since the plan");
    expect(within(runView()).getByRole("status").textContent).toBe(
      "The plan changed before your approval, and nothing was approved. Read each row marked \u201cChanged since the plan\u201d, then approve again. Plan: 3 changes on 2 issues"
    );
  } finally {
    bar.restore();
  }
});

test("a question from Dispatch survives a stream that drops before it arrives", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    const opened = () =>
      bar.streams.filter((one) => one.path === "/api/v2/going-runs/run-1/events").length;
    expect(opened()).toBe(1);
    await act(async () => bar.streams.at(-1)?.drop());
    await flush();
    expect(opened()).toBe(2);
    await give(bar, "run-1", "reply", { text: QUESTION });
    expect(runView().textContent).toContain(QUESTION);
  } finally {
    bar.restore();
  }
});

test("a question from Dispatch stays one press away after the bar closes", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "reply", { text: QUESTION });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(runView().textContent).toContain(QUESTION);
    bar.reopen();
    await flush();
    expect(keptLines()[0]?.textContent).toContain(`A question for you: “${ASKED}”`);
    await openKept(bar);
    await give(bar, "run-1", "reply", { text: QUESTION });
    expect(runView().textContent).toContain(QUESTION);
    expect(screen.getByRole("combobox", { name: "Answer" })).toBe(box());
  } finally {
    bar.restore();
  }
});

test("words typed while the changes are made wait in the box after the bar closes and opens", async () => {
  const bar = openBar();
  try {
    await approve(bar);
    await typeWords(bar, "and P2 for DEMO-16");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(runView().textContent).toContain("Your words wait in the box");
    bar.reopen();
    await flush();
    await openKept(bar);
    expect(box().value).toBe("and P2 for DEMO-16");
  } finally {
    bar.restore();
  }
});

test("words typed while a correction stops the run stay in the box", async () => {
  const bar = openBar();
  const stop = Promise.withResolvers<void>();
  bar.answers.set(`PUT ${stateOf("run-1")}`, () =>
    stop.promise.then(() => stoppedOf(bar, "run-1"))
  );
  try {
    await planSeen(bar);
    await typeWords(bar, "and tell nobody");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(box().value).toBe("");
    await bar.user.paste("and DEMO-16 too");
    await act(async () => stop.resolve());
    await flush();
    expect(started(bar).map(wordsOf)).toEqual([ASKED, "and tell nobody"]);
    expect(box().value).toBe("and DEMO-16 too");
  } finally {
    bar.restore();
  }
});

test("Escape with words in the box leaves the run working, and the words come back with it", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await bar.user.paste("also DEMO-16");
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(writes(bar, "PUT", stateOf("run-1"))).toEqual([]);
    bar.reopen();
    await flush();
    await openKept(bar);
    expect(box().value).toBe("also DEMO-16");
  } finally {
    bar.restore();
  }
});

test("Escape in the empty box stops a working run and gives back the words that started it", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(writes(bar, "PUT", stateOf("run-1"))).toEqual([{ state: "stopped" }]);
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(box().value).toBe(ASKED);
    expect(keptLines()).toEqual([]);
  } finally {
    bar.restore();
  }
});

test("a run whose stop at Escape never reached Dispatch comes back to the bar's kept runs, and can be stopped there", async () => {
  const bar = openBar();
  let reached = false;
  bar.answers.set(`PUT ${stateOf("run-1")}`, () => {
    if (!reached) throw new ApiError(503, { code: "UNAVAILABLE", error: "try later" });
    return stoppedOf(bar, "run-1");
  });
  try {
    await startRun(bar);
    await bar.user.keyboard("{Escape}");
    await tick(3000, 100);
    expect(screen.queryByTestId("plan-run")).toBeNull();
    await bar.user.clear(box());
    await flush();
    expect(keptLines()[0]?.textContent).toContain(ASKED);
    reached = true;
    await openKept(bar);
    await bar.user.keyboard("{Escape}");
    await tick(3000, 100);
    await bar.user.clear(box());
    await flush();
    expect(runOf(bar, "run-1").state).toBe("stopped");
    expect(keptLines()).toEqual([]);
  } finally {
    bar.restore();
  }
});

test("Escape in the empty box stops a run just started, before its first read comes back", async () => {
  const bar = openBar();
  try {
    bar.readHold.current = Promise.withResolvers<void>().promise;
    await startRun(bar);
    expect(runView().textContent).toContain("Working");
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(writes(bar, "PUT", stateOf("run-1"))).toEqual([{ state: "stopped" }]);
    expect(box().value).toBe(ASKED);
  } finally {
    bar.restore();
  }
});

test("Escape in the empty box stops a run that is making the changes, and keeps what it made", async () => {
  const bar = openBar();
  try {
    await approve(bar);
    expect(runView().textContent).toContain("Making the changes");
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(writes(bar, "PUT", stateOf("run-1"))).toEqual([{ state: "stopped" }]);
    bar.reopen();
    await flush();
    expect(keptLines()[0]?.textContent).toContain(ASKED);
  } finally {
    bar.restore();
  }
});

test("Escape does nothing to a kept plan that has not been read yet", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    const read = Promise.withResolvers<void>();
    bar.readHold.current = read.promise;
    bar.reopen({ forgetReads: true });
    await flush();
    await openKept(bar);
    expect(screen.queryByRole("region", { name: "Plan" })).toBeNull();
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(writes(bar, "PUT", stateOf("run-1"))).toEqual([]);
    bar.readHold.current = undefined;
    await act(async () => read.resolve());
    bar.reopen();
    await flush();
    expect(keptLines()[0]?.textContent).toContain(`“${ASKED}”`);
  } finally {
    bar.restore();
  }
});

test("the focus stays in the box after Undo and after Open", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => ({ lines: [], run: "run-1" }));
  try {
    await madeThree(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), undoable: false });
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await flush();
    expect(document.activeElement).toBe(box());
  } finally {
    bar.restore();
  }
  const again = openBar();
  try {
    await planSeen(again);
    again.reopen();
    await flush();
    await openKept(again);
    expect(document.activeElement).toBe(box());
  } finally {
    again.restore();
  }
});

test("Try again after a start whose answer never came sends the same request key", async () => {
  const bar = openBar();
  let starts = 0;
  bar.answers.set("POST /api/v2/going-runs", (body) => {
    starts += 1;
    if (!bar.runs.has("run-1")) bar.runs.set("run-1", changeRun({ words: wordsOf(body) }));
    if (starts === 1) throw new TypeError("Failed to fetch");
    return runOf(bar, "run-1");
  });
  try {
    await startRun(bar);
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const keys = bar.sent
      .filter((one) => one.method === "POST" && one.path === "/api/v2/going-runs")
      .map((one) => one.key);
    expect(keys).toHaveLength(2);
    expect(keys[0]).toBeDefined();
    expect(keys[1]).toBe(keys[0]);
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("two sends after a lost answer, with the saved mode loaded between them, have one body and one key", async () => {
  const saved = Promise.withResolvers<{ readonly mode: "auto_review" }>();
  const bar = openBar({ approvalMode: () => saved.promise });
  const makes = bar.answers.get("POST /api/v2/going-runs");
  let starts = 0;
  bar.answers.set("POST /api/v2/going-runs", (body) => {
    starts += 1;
    if (starts === 1) throw new TypeError("Failed to fetch");
    return makes?.(body);
  });
  try {
    await startRun(bar);
    await act(async () => saved.resolve({ mode: "auto_review" }));
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const posts = bar.sent.filter(
      (one) => one.method === "POST" && one.path === "/api/v2/going-runs"
    );
    expect(posts).toHaveLength(2);
    expect(posts[1]?.key).toBe(posts[0]?.key);
    expect(posts[1]?.body).toEqual(posts[0]?.body);
  } finally {
    bar.restore();
  }
});

test("while a lost start's key is kept, its mode and level are shown and locked, Try again sends the same body, and new words free them", async () => {
  const bar = openBar({ savedMode: "auto_review" });
  const makes = bar.answers.get("POST /api/v2/going-runs");
  let starts = 0;
  bar.answers.set("POST /api/v2/going-runs", (body) => {
    starts += 1;
    if (starts <= 2) throw new TypeError("Failed to fetch");
    return makes?.(body);
  });
  const approvals = () => screen.getByRole("button", { name: /^Approvals/u });
  const level = () => screen.getByRole("button", { name: /^Level: /u });
  try {
    await startRun(bar);
    expect(approvals().textContent).toBe("Approvals: Auto-review");
    expect(approvals()).toHaveAttribute("aria-disabled", "true");
    expect(approvals()).toHaveAccessibleDescription(
      "This request was sent with Auto-review. Type new words to use another mode."
    );
    expect(level()).toHaveAttribute("aria-disabled", "true");
    await bar.user.click(approvals());
    expect(
      screen.queryByRole("radiogroup", { name: "Approvals for this conversation" })
    ).toBeNull();
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const posts = bar.sent.filter(
      (one) => one.method === "POST" && one.path === "/api/v2/going-runs"
    );
    expect(posts).toHaveLength(2);
    expect(posts[1]?.key).toBe(posts[0]?.key);
    expect(posts[1]?.body).toEqual(posts[0]?.body);
    expect(approvals()).toHaveAttribute("aria-disabled", "true");
    await typeWords(bar, "set DEMO-16 to P2 as well");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(approvals()).not.toHaveAttribute("aria-disabled");
    expect(level()).not.toHaveAttribute("aria-disabled");
  } finally {
    bar.restore();
  }
});

async function lostWithAutoReview(): Promise<Bar> {
  const bar = openBar({ savedMode: "auto_review" });
  const makes = bar.answers.get("POST /api/v2/going-runs");
  let starts = 0;
  bar.answers.set("POST /api/v2/going-runs", (body) => {
    starts += 1;
    if (starts === 1) throw new TypeError("Failed to fetch");
    return makes?.(body);
  });
  await startRun(bar);
  return bar;
}

function startsOf(bar: Bar): Bar["sent"] {
  return bar.sent.filter((one) => one.method === "POST" && one.path === "/api/v2/going-runs");
}

const approvalsControl = () => screen.getByRole("button", { name: /^Approvals/u });

test("words typed after a lost answer free the mode, hide Try again, and Enter sends the mode shown with a new key", async () => {
  const bar = await lostWithAutoReview();
  try {
    await typeWords(bar, "set DEMO-16 to P2 as well");
    expect(approvalsControl()).not.toHaveAttribute("aria-disabled");
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
    await bar.user.click(approvalsControl());
    await bar.user.click(
      within(screen.getByRole("radiogroup", { name: "Approvals for this conversation" })).getByRole(
        "radio",
        { name: /^Ask/u }
      )
    );
    await bar.user.click(box());
    await bar.user.keyboard("{Enter}");
    await flush();
    const [first, next] = startsOf(bar);
    expect(Reflect.get(next?.body as object, "mode")).toBe("ask");
    expect(next?.key).not.toBe(first?.key);
  } finally {
    bar.restore();
  }
});

test("words typed after a lost answer and cleared again bring back the lock and Try again with the first send's body and key", async () => {
  const bar = await lostWithAutoReview();
  try {
    await typeWords(bar, "set DEMO-16 to P2 as well");
    await bar.user.clear(box());
    await flush();
    expect(approvalsControl()).toHaveAttribute("aria-disabled", "true");
    expect(approvalsControl().textContent).toBe("Approvals: Auto-review");
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const [first, next] = startsOf(bar);
    expect(next?.key).toBe(first?.key);
    expect(next?.body).toEqual(first?.body);
  } finally {
    bar.restore();
  }
});

test("a follow-up whose chip the person can no longer see says so in one line, and Ask without it sends the words with no chip and is answered", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await answered(bar, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    await flush();
    const makes = bar.answers.get("POST /api/v2/going-runs");
    bar.answers.set("POST /api/v2/going-runs", (body) => {
      const context = Reflect.get(body as object, "context") as RunContext;
      if (context.project === "DEMO")
        throw new ApiError(404, { code: "PROJECT_NOT_FOUND", error: "project not found" });
      return makes?.(body);
    });
    await typeWords(bar, "and close DEMO-7");
    await bar.user.keyboard("{Enter}");
    await flush();
    const notice = screen
      .getAllByText("You can no longer see DEMO, so this request cannot use it.")
      .filter((one) => one.getAttribute("role") !== "status");
    expect(notice).toHaveLength(1);
    expect(startsOf(bar)).toHaveLength(2);
    expect(runView().textContent).toContain("Two are open: DEMO-7 and DEMO-10.");
    expect(runView().textContent).not.toContain("Dispatch can no longer show this.");
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
    expect(screen.getByTestId("search-scope").textContent).toContain("DEMO");
    await bar.user.click(screen.getByRole("button", { name: "Ask without DEMO" }));
    await flush();
    const [, refused, asked] = startsOf(bar);
    expect(asked?.key).not.toBe(refused?.key);
    expect(asked?.body).toEqual(
      expect.objectContaining({
        context: expect.objectContaining({ issue: "", path: "", project: "" }),
        continues: "run-1",
        words: "and close DEMO-7",
      })
    );
    expect(screen.queryByTestId("search-scope")).toBeNull();
    expect(screen.queryByText(/You can no longer see/u)).toBeNull();
    await answered(bar, "run-2", "DEMO-7 is closed.");
    await flush();
    expect(runView().textContent).toContain("DEMO-7 is closed.");
  } finally {
    bar.restore();
  }
});

test("Try again after a start Dispatch refused sends a new request key, and other words can be sent", async () => {
  const bar = openBar();
  let starts = 0;
  bar.answers.set("POST /api/v2/going-runs", () => {
    starts += 1;
    throw new ApiError(409, { code: "GOING_RUN_NOT_ENDED", error: "wait for the run to end" });
  });
  try {
    await startRun(bar);
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    await typeWords(bar, "set DEMO-16 to P2");
    await bar.user.keyboard("{Enter}");
    await flush();
    const posts = bar.sent.filter(
      (one) => one.method === "POST" && one.path === "/api/v2/going-runs"
    );
    expect(starts).toBe(3);
    expect(new Set(posts.map((one) => one.key)).size).toBe(3);
    expect(posts.map((one) => wordsOf(one.body))).toEqual([ASKED, ASKED, "set DEMO-16 to P2"]);
  } finally {
    bar.restore();
  }
});

test("a run stopped at a limit after making a change offers Continue, and keeps its result above", async () => {
  const bar = openBar();
  try {
    await approve(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        [
          { ...planRow(0), state: "done" },
          ...threeRows.slice(1).map((row) => ({ ...row, state: "approved" as const })),
        ],
        { state: "approved" }
      ),
      state: "stopped",
      stop_reason: "CALL_BUDGET: the run used its model calls",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: ["continue"], state: "stopped" });
    await bar.user.click(screen.getByRole("button", { name: "Continue" }));
    await flush();
    expect(started(bar)[1]).toEqual(expect.objectContaining({ continues: "run-1" }));
    expect(runView().querySelector("[data-plan-earlier]")?.textContent).toContain(
      "Applied 1 of 3 changes"
    );
  } finally {
    bar.restore();
  }
});

async function firstStoppedBeforeItStarted(fails = false): Promise<{
  readonly bar: ReturnType<typeof openBar>;
  readonly release: () => void;
}> {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  const held = Promise.withResolvers<void>();
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    await held.promise;
    if (fails)
      throw new ApiError(500, { code: "SERVER", error: "Dispatch could not start the change" });
    return starts(body);
  });
  await typeWords(bar, ASKED);
  await bar.user.keyboard("{Enter}");
  await flush();
  await bar.user.click(screen.getByRole("button", { name: "Stop" }));
  await flush();
  return { bar, release: () => held.resolve() };
}

test("words typed after a stopped first request carry on from the run the server made", async () => {
  const { bar, release } = await firstStoppedBeforeItStarted();
  try {
    await act(async () => release());
    await flush();
    await tick(300, 50);
    await typeWords(bar, "set DEMO-16 to P2 as well");
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    const posts = writes(bar, "POST", "/api/v2/going-runs");
    expect(Reflect.get(posts[posts.length - 1] as object, "continues")).toBe("run-1");
    expect(runView().querySelector("[data-plan-carried]")).toBeNull();
    const asking = runView().textContent ?? "";
    expect(asking).toContain(ASKED);
    expect(asking).toContain("set DEMO-16 to P2 as well");
  } finally {
    release();
    bar.restore();
  }
});

test("words typed after a stop whose request never made a run say the earlier turn is not carried", async () => {
  const { bar, release } = await firstStoppedBeforeItStarted(true);
  try {
    await act(async () => release());
    await flush();
    await tick(300, 50);
    await typeWords(bar, "set DEMO-16 to P2 as well");
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    const posts = writes(bar, "POST", "/api/v2/going-runs");
    expect(Reflect.get(posts[posts.length - 1] as object, "continues")).toBeUndefined();
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toBe(
      `Not carried: “${ASKED}”. This request does not include it.`
    );
  } finally {
    release();
    bar.restore();
  }
});

test("Try again after a lost follow-up sends the body the first request sent", async () => {
  const { bar, release } = await firstStoppedBeforeItStarted();
  try {
    await act(async () => release());
    await flush();
    await tick(300, 50);
    const starts = bar.answers.get("POST /api/v2/going-runs");
    if (starts === undefined) throw new Error("nothing starts a run in the fixture");
    let lost = 0;
    bar.answers.set("POST /api/v2/going-runs", (body: unknown) => {
      lost += 1;
      if (lost === 1) throw new TypeError("Failed to fetch");
      return starts(body);
    });
    await typeWords(bar, "set DEMO-16 to P2 as well");
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    await tick(300, 50);
    const posts = bar.sent.filter(
      (one) => one.method === "POST" && one.path === "/api/v2/going-runs"
    );
    const last = posts[posts.length - 1];
    const before = posts[posts.length - 2];
    expect(last?.key).toBe(before?.key);
    expect(Reflect.get(last?.body as object, "continues")).toBe(
      Reflect.get(before?.body as object, "continues")
    );
    expect(Reflect.get(last?.body as object, "continues")).toBe("run-1");
    expect(runView().querySelector("[data-plan-carried]")).toBeNull();
  } finally {
    release();
    bar.restore();
  }
});

test("Try again on a follow-up that carries nothing says the earlier turns are not carried", async () => {
  const { bar, release } = await firstStoppedBeforeItStarted(true);
  try {
    await act(async () => release());
    await flush();
    await tick(300, 50);
    bar.answers.set("POST /api/v2/going-runs", () => {
      throw new TypeError("Failed to fetch");
    });
    await typeWords(bar, "set DEMO-16 to P2 as well");
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    await tick(300, 50);
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toBe(
      `Not carried: “${ASKED}”. This request does not include it.`
    );
  } finally {
    release();
    bar.restore();
  }
});

function lastStart(bar: Bar): unknown {
  const posts = writes(bar, "POST", "/api/v2/going-runs");
  return posts[posts.length - 1];
}

async function sendWords(bar: Bar, words: string): Promise<void> {
  await typeWords(bar, words);
  await bar.user.keyboard("{Enter}");
  await flush();
  await tick(300, 50);
}

async function stopNow(bar: Bar): Promise<void> {
  await bar.user.click(screen.getByRole("button", { name: "Stop" }));
  await flush();
  await tick(300, 50);
}

test("Try again keeps the line that says the earlier turns were not carried", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  let posts = 0;
  bar.answers.set("POST /api/v2/going-runs", (body: unknown) => {
    posts += 1;
    if (posts === 2) throw new TypeError("Failed to fetch");
    if (posts === 3)
      throw new ApiError(409, { code: "GOING_RUN_NOT_LATEST", error: "not the latest run" });
    if (posts === 4) throw new TypeError("Failed to fetch");
    return starts(body);
  });
  try {
    await planSeen(bar);
    await sendWords(bar, "and DEMO-16 too");
    await sendWords(bar, "only DEMO-16");
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toContain("Not carried");
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    await tick(300, 50);
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toContain("Not carried");
  } finally {
    bar.restore();
  }
});

test("other words after a lost follow-up carry on from the run that follow-up named, and name it", async () => {
  const { bar, release } = await firstStoppedBeforeItStarted();
  try {
    await act(async () => release());
    await flush();
    await tick(300, 50);
    const starts = bar.answers.get("POST /api/v2/going-runs");
    if (starts === undefined) throw new Error("nothing starts a run in the fixture");
    let posts = 0;
    bar.answers.set("POST /api/v2/going-runs", (body: unknown) => {
      posts += 1;
      if (posts === 1) throw new TypeError("Failed to fetch");
      return starts(body);
    });
    await sendWords(bar, "set DEMO-16 to P2 as well");
    await sendWords(bar, "set DEMO-17 to P2 instead");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-1");
    expect(carriedLine()).toBe(
      "Not carried: “set DEMO-16 to P2 as well”. This request does not include it."
    );
  } finally {
    release();
    bar.restore();
  }
});

test("Continue after a stopped follow-up carries on from the run that follow-up named", async () => {
  const { bar, release } = await firstStoppedBeforeItStarted();
  try {
    await act(async () => release());
    await flush();
    await tick(300, 50);
    const starts = bar.answers.get("POST /api/v2/going-runs");
    if (starts === undefined) throw new Error("nothing starts a run in the fixture");
    const held = Promise.withResolvers<void>();
    let posts = 0;
    bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
      posts += 1;
      if (posts === 1) {
        await held.promise;
        throw new ApiError(422, { code: "VALIDATION", error: "Dispatch did not take the words" });
      }
      return starts(body);
    });
    await typeWords(bar, "set DEMO-16 to P2 as well");
    await bar.user.keyboard("{Enter}");
    await flush();
    await stopNow(bar);
    await act(async () => held.resolve());
    await flush();
    await tick(300, 50);
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    const press = within(end).getByRole("button", { name: "Continue" });
    await act(async () => {
      press.click();
      for (let turn = 0; turn < 50; turn += 1) await Promise.resolve();
    });
    await flush();
    await tick(300, 50);
    await tick(700, 100);
    await flush();
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-1");
    expect(runView().querySelector("[data-plan-carried]")).toBeNull();
  } finally {
    release();
    bar.restore();
  }
});

test("a follow-up stopped before Dispatch had it is named as not carried, and the rest goes on", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  const held = Promise.withResolvers<void>();
  let posts = 0;
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    posts += 1;
    if (posts === 2) {
      await held.promise;
      throw new TypeError("Failed to fetch");
    }
    return starts(body);
  });
  try {
    await planSeen(bar);
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    await stopNow(bar);
    await act(async () => held.resolve());
    await flush();
    await tick(300, 50);
    await sendWords(bar, "and DEMO-17 too");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-1");
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toBe(
      "Not carried: “and DEMO-16 too”. This request does not include it."
    );
    const heading = runView().querySelector<HTMLElement>("[data-plan-turn]")?.textContent ?? "";
    expect(heading).toContain("and DEMO-17 too");
    expect(heading).not.toContain("and DEMO-16 too");
  } finally {
    held.resolve();
    bar.restore();
  }
});

test("Try again after a request Dispatch still holds under its key sends that key again", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  let posts = 0;
  bar.answers.set("POST /api/v2/going-runs", (body: unknown) => {
    posts += 1;
    if (posts === 1)
      throw new ApiError(409, { code: "KEY_IN_FLIGHT", error: "the key's request is in flight" });
    return starts(body);
  });
  try {
    await startRun(bar);
    await tick(300, 50);
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const keys = bar.sent
      .filter((one) => one.method === "POST" && one.path === "/api/v2/going-runs")
      .map((one) => one.key);
    expect(keys).toHaveLength(2);
    expect(keys[1]).toBe(keys[0]);
  } finally {
    bar.restore();
  }
});

test("words after a stop whose call failed stop that run again before they go", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  const held = Promise.withResolvers<void>();
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    await held.promise;
    return starts(body);
  });
  let stops = 0;
  bar.answers.set("PUT /api/v2/going-runs/run-1/state", () => {
    stops += 1;
    if (stops <= 2) throw new ApiError(503, { code: "UNAVAILABLE", error: "try later" });
    return { ...runOf(bar, "run-1"), state: "stopped" };
  });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await flush();
    await stopNow(bar);
    await act(async () => held.resolve());
    await tick(3000, 100);
    const before = writes(bar, "PUT", "/api/v2/going-runs/run-1/state").length;
    await sendWords(bar, "set DEMO-16 to P2 as well");
    await tick(3000, 100);
    const sent = bar.sent.filter(
      (one) =>
        (one.method === "PUT" && one.path === "/api/v2/going-runs/run-1/state") ||
        (one.method === "POST" && one.path === "/api/v2/going-runs")
    );
    const after = sent.slice(-2).map((one) => `${one.method} ${one.path}`);
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state").length).toBeGreaterThan(before);
    expect(after).toEqual(["PUT /api/v2/going-runs/run-1/state", "POST /api/v2/going-runs"]);
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-1");
  } finally {
    held.resolve();
    bar.restore();
  }
});

function losesTheResend(bar: Bar, fourth: () => Promise<void> | void = () => undefined): void {
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  let posts = 0;
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    posts += 1;
    if (posts === 2) throw new TypeError("Failed to fetch");
    if (posts === 3)
      throw new ApiError(409, { code: "GOING_RUN_NOT_LATEST", error: "not the latest run" });
    if (posts === 4) {
      await fourth();
      throw new TypeError("Failed to fetch");
    }
    return starts(body);
  });
}

test("other words after a lost resend keep the line that says the earlier turns were not carried", async () => {
  const bar = openBar();
  losesTheResend(bar);
  try {
    await planSeen(bar);
    await sendWords(bar, "and DEMO-16 too");
    await sendWords(bar, "only DEMO-16");
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toContain("Not carried");
    await sendWords(bar, "only DEMO-17");
    expect(wordsOf(lastStart(bar))).toBe("only DEMO-17");
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toContain("Not carried");
  } finally {
    bar.restore();
  }
});

test("Continue after a lost resend was stopped keeps the line that says the earlier turns were not carried", async () => {
  const bar = openBar();
  const held = Promise.withResolvers<void>();
  losesTheResend(bar, () => held.promise);
  try {
    await planSeen(bar);
    await sendWords(bar, "and DEMO-16 too");
    await typeWords(bar, "only DEMO-16");
    await bar.user.keyboard("{Enter}");
    await flush();
    await stopNow(bar);
    await act(async () => held.resolve());
    await flush();
    await tick(300, 50);
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toContain("Not carried");
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    const press = within(end).getByRole("button", { name: "Continue" });
    await act(async () => {
      press.click();
      for (let turn = 0; turn < 50; turn += 1) await Promise.resolve();
    });
    await flush();
    await tick(700, 100);
    await flush();
    expect(wordsOf(lastStart(bar))).toBe("only DEMO-16");
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toContain("Not carried");
  } finally {
    held.resolve();
    bar.restore();
  }
});

test("other words after a failed request name it and keep naming the follow-up that was not carried", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  const held = Promise.withResolvers<void>();
  let posts = 0;
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    posts += 1;
    if (posts === 2) {
      await held.promise;
      throw new TypeError("Failed to fetch");
    }
    if (posts === 3) throw new TypeError("Failed to fetch");
    return starts(body);
  });
  try {
    await planSeen(bar);
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    await stopNow(bar);
    await act(async () => held.resolve());
    await flush();
    await tick(300, 50);
    await sendWords(bar, "and DEMO-17 too");
    await sendWords(bar, "and DEMO-18 too");
    expect(wordsOf(lastStart(bar))).toBe("and DEMO-18 too");
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toBe(
      "Not carried: “and DEMO-16 too” and “and DEMO-17 too”. This request does not include them."
    );
  } finally {
    held.resolve();
    bar.restore();
  }
});

function holdPosts(bar: Bar, fates: Readonly<Record<number, "lose" | "keep">>): () => void {
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  let posts = 0;
  let gate = Promise.withResolvers<void>();
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    posts += 1;
    const fate = fates[posts];
    if (fate === undefined) return starts(body);
    await gate.promise;
    gate = Promise.withResolvers<void>();
    if (fate === "lose") throw new TypeError("Failed to fetch");
    return starts(body);
  });
  return () => gate.resolve();
}

async function stopHeld(bar: Bar, words: string, release: () => void): Promise<void> {
  await typeWords(bar, words);
  await bar.user.keyboard("{Enter}");
  await flush();
  await stopNow(bar);
  await act(async () => release());
  await flush();
  await tick(300, 50);
}

function carriedLine(): string | null {
  return runView().querySelector("[data-plan-carried]")?.textContent ?? null;
}

function heard(): { readonly corrections: readonly string[]; readonly words: string | undefined } {
  const turn = runView().querySelector<HTMLElement>("[data-plan-turn]");
  const corrections = turn?.querySelectorAll("[data-plan-corrections] li") ?? [];
  return {
    corrections: [...corrections].map((one) => one.textContent ?? ""),
    words: turn?.querySelector("h2")?.textContent ?? undefined,
  };
}

test("the same words typed again after a lost follow-up are carried, and no line calls them lost", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 2: "lose" });
  try {
    await planSeen(bar);
    await stopHeld(bar, "and DEMO-16 too", release);
    await sendWords(bar, "and DEMO-16 too");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-1");
    expect(wordsOf(lastStart(bar))).toBe("and DEMO-16 too");
    expect(carriedLine()).toBeNull();
    expect(heard()).toEqual({ corrections: ["and DEMO-16 too"], words: ASKED });
  } finally {
    release();
    bar.restore();
  }
});

test("a lost Try again of a request Dispatch already has does not call that request lost", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 2: "lose" });
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      state: "failed",
      stop_reason: "MODEL_UNAVAILABLE: the model did not answer",
    });
    await give(bar, "run-1", "end", { offers: [], state: "failed" });
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    await stopNow(bar);
    await act(async () => release());
    await flush();
    await tick(300, 50);
    await sendWords(bar, "and DEMO-16 too");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-1");
    expect(carriedLine()).toBeNull();
    expect(heard()).toEqual({ corrections: ["and DEMO-16 too"], words: ASKED });
  } finally {
    release();
    bar.restore();
  }
});

test("a first request lost at its stop stays named after later turns, and the heading leaves it out", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 1: "lose" });
  try {
    await stopHeld(bar, ASKED, release);
    await sendWords(bar, "set DEMO-16 to P2 as well");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    await showPlan(bar, changePlan(threeRows));
    await tick(700, 100);
    await sendWords(bar, "and DEMO-17 too");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-1");
    expect(carriedLine()).toBe(`Not carried: “${ASKED}”. This request does not include it.`);
    expect(heard()).toEqual({
      corrections: ["and DEMO-17 too"],
      words: "set DEMO-16 to P2 as well",
    });
  } finally {
    release();
    bar.restore();
  }
});

test("a follow-up lost at its stop stays named, and out of the heading, after the bar closes and opens", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 2: "lose" });
  try {
    await planSeen(bar);
    await stopHeld(bar, "and DEMO-16 too", release);
    await sendWords(bar, "and DEMO-17 too");
    await showPlan(bar, changePlan(threeRows, { run: "run-2" }), "run-2");
    await tick(700, 100);
    const line = "Not carried: “and DEMO-16 too”. This request does not include it.";
    expect(carriedLine()).toBe(line);
    bar.reopen();
    await flush();
    await openKept(bar);
    expect(carriedLine()).toBe(line);
    expect(heard()).toEqual({ corrections: ["and DEMO-17 too"], words: ASKED });
  } finally {
    release();
    bar.restore();
  }
});

test("a request carried after a lost first one leaves only the lost one named", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 1: "lose", 2: "keep" });
  try {
    await stopHeld(bar, ASKED, release);
    await stopHeld(bar, "set DEMO-16 to P2 as well", release);
    await sendWords(bar, "and DEMO-17 too");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-1");
    expect(carriedLine()).toBe(`Not carried: “${ASKED}”. This request does not include it.`);
    expect(heard()).toEqual({
      corrections: ["and DEMO-17 too"],
      words: "set DEMO-16 to P2 as well",
    });
  } finally {
    release();
    bar.restore();
  }
});

test("two follow-ups lost in a row are both named", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 2: "lose", 3: "lose" });
  try {
    await planSeen(bar);
    await stopHeld(bar, "and DEMO-16 too", release);
    await stopHeld(bar, "and DEMO-17 too", release);
    await sendWords(bar, "and DEMO-18 too");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-1");
    expect(carriedLine()).toBe(
      "Not carried: “and DEMO-16 too” and “and DEMO-17 too”. This request does not include them."
    );
    expect(heard()).toEqual({ corrections: ["and DEMO-18 too"], words: ASKED });
  } finally {
    release();
    bar.restore();
  }
});

test("Continue after a stop whose calls failed stops that run before the request goes again", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 1: "keep" });
  let stops = 0;
  bar.answers.set("PUT /api/v2/going-runs/run-1/state", () => {
    stops += 1;
    if (stops <= 2) throw new ApiError(503, { code: "UNAVAILABLE", error: "try later" });
    return stoppedOf(bar, "run-1");
  });
  try {
    await stopHeld(bar, ASKED, release);
    expect(stops).toBe(2);
    const before = bar.sent.length;
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    const press = within(end).getByRole("button", { name: "Continue" });
    await act(async () => {
      press.click();
      for (let turn = 0; turn < 50; turn += 1) await Promise.resolve();
    });
    await flush();
    await tick(300, 50);
    const sent = bar.sent
      .slice(before)
      .filter(
        (one) =>
          (one.method === "PUT" && one.path === stateOf("run-1")) ||
          (one.method === "POST" && one.path === "/api/v2/going-runs")
      )
      .map((one) => `${one.method} ${one.path}`);
    expect(sent).toEqual([`PUT ${stateOf("run-1")}`, "POST /api/v2/going-runs"]);
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(runOf(bar, "run-1").state).toBe("stopped");
  } finally {
    release();
    bar.restore();
  }
});

test("Continue onto a stopped follow-up's own run, then lost at its stop, does not call that follow-up lost", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 2: "keep", 3: "lose" });
  try {
    await planSeen(bar);
    await stopHeld(bar, "and DEMO-16 too", release);
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    const press = within(end).getByRole("button", { name: "Continue" });
    await act(async () => {
      press.click();
      for (let turn = 0; turn < 50; turn += 1) await Promise.resolve();
    });
    await flush();
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-2");
    await stopNow(bar);
    await act(async () => release());
    await flush();
    await tick(300, 50);
    await sendWords(bar, "and DEMO-17 too");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-2");
    expect(carriedLine()).toBeNull();
    expect(heard()).toEqual({ corrections: ["and DEMO-16 too", "and DEMO-17 too"], words: ASKED });
  } finally {
    release();
    bar.restore();
  }
});

test("Start over sends the turns of the heading and keeps naming the one Dispatch never had", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 2: "lose" });
  try {
    await planSeen(bar);
    await stopHeld(bar, "and DEMO-16 too", release);
    await sendWords(bar, "and DEMO-17 too");
    bar.runs.set("run-2", { ...runOf(bar, "run-2"), state: "waiting" });
    await give(bar, "run-2", "plan", { plan: 1, state: "waiting" });
    await bar.user.click(screen.getByRole("button", { name: "Start over" }));
    await flush();
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(wordsOf(lastStart(bar))).toBe(`${ASKED}\nand DEMO-17 too`);
    expect(carriedLine()).toBe("Not carried: “and DEMO-16 too”. This request does not include it.");
    expect(heard()).toEqual({ corrections: ["and DEMO-17 too"], words: ASKED });
  } finally {
    release();
    bar.restore();
  }
});

test("a request sent alone after an earlier result names that result, and only it once a later result is carried", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => ({ lines: [], run: "run-1" }));
  try {
    await madeThree(bar);
    const starts = bar.answers.get("POST /api/v2/going-runs");
    if (starts === undefined) throw new Error("nothing starts a run in the fixture");
    bar.answers.set("POST /api/v2/going-runs", (body: unknown) => {
      if (Reflect.get(body as object, "continues") === "run-1") {
        throw new ApiError(409, { code: "GOING_RUN_NOT_LATEST", error: "not the latest run" });
      }
      return starts(body);
    });
    await sendWords(bar, "and set DEMO-16 to P2");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(carriedLine()).toBe("Not carried: the turn above. This request does not include it.");
    bar.runs.set("run-2", {
      ...runOf(bar, "run-2"),
      plan: changePlan(landed(threeRows), { run: "run-2", state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-2", "end", { offers: [], state: "done" });
    await sendWords(bar, "and set DEMO-17 to P2");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-2");
    expect(runView().querySelectorAll("[data-plan-earlier]")).toHaveLength(2);
    expect(carriedLine()).toBe(
      "Not carried: the first turn above. This request does not include it."
    );
  } finally {
    bar.restore();
  }
});

test("a request sent alone after a result whose run Dispatch deleted names the line left for it above, never its words", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => ({ lines: [], run: "run-1" }));
  try {
    await madeThree(bar);
    const starts = bar.answers.get("POST /api/v2/going-runs");
    if (starts === undefined) throw new Error("nothing starts a run in the fixture");
    bar.answers.set("POST /api/v2/going-runs", (body: unknown) => {
      if (Reflect.get(body as object, "continues") === "run-1") {
        throw new ApiError(404, { code: "GOING_RUN_NOT_FOUND", error: "The run was not found." });
      }
      return starts(body);
    });
    await sendWords(bar, "and set DEMO-16 to P2");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(runView().querySelectorAll("[data-plan-earlier]")).toHaveLength(0);
    expect(runView().querySelector("[data-plan-gone]")?.textContent).toBe(
      "Dispatch can no longer show this."
    );
    expect(runView().textContent).not.toContain(ASKED);
    expect(carriedLine()).toBe("Not carried: the turn above. This request does not include it.");
  } finally {
    bar.restore();
  }
});

test("words typed after a failed Try again of a request Dispatch has keep that request in the heading", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  let posts = 0;
  bar.answers.set("POST /api/v2/going-runs", (body: unknown) => {
    posts += 1;
    if (posts === 2) throw new TypeError("Failed to fetch");
    return starts(body);
  });
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      state: "failed",
      stop_reason: "MODEL_UNAVAILABLE: the model did not answer",
    });
    await give(bar, "run-1", "end", { offers: [], state: "failed" });
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    await tick(300, 50);
    expect(screen.getByRole("button", { name: "Try again" })).toBeDefined();
    await sendWords(bar, "and DEMO-16 too");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-1");
    expect(carriedLine()).toBeNull();
    expect(heard()).toEqual({ corrections: ["and DEMO-16 too"], words: ASKED });
  } finally {
    bar.restore();
  }
});

test("a long request Dispatch never had is named by the start of its first line", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 1: "lose" });
  const long = `set DEMO-15 to P1 and write ${"why ".repeat(30)}\nand tell its owner`;
  try {
    await stopHeld(bar, long, release);
    await sendWords(bar, "set DEMO-16 to P2 as well");
    expect(carriedLine()).toBe(
      `Not carried: “${long.slice(0, 60).trimEnd()}…”. This request does not include it.`
    );
  } finally {
    release();
    bar.restore();
  }
});

function loseSecondAnswer(bar: Bar): void {
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  let posts = 0;
  bar.answers.set("POST /api/v2/going-runs", (body: unknown) => {
    posts += 1;
    if (posts === 2) {
      starts(body);
      throw new TypeError("Failed to fetch");
    }
    if (Reflect.get(body as object, "continues") === "run-1" && posts === 3) {
      throw new ApiError(409, { code: "GOING_RUN_NOT_LATEST", error: "not the latest run" });
    }
    return starts(body);
  });
}

test("Start over after an approved result says only that this request does not include it", async () => {
  const bar = openBar();
  try {
    await madeThree(bar);
    await sendWords(bar, "and set DEMO-16 to P2");
    bar.runs.set("run-2", {
      ...runOf(bar, "run-2"),
      state: "failed",
      stop_reason: "HISTORY_TOO_LARGE: the saved history is more than 2 MiB",
    });
    await give(bar, "run-2", "end", { offers: [], state: "failed" });
    await bar.user.click(screen.getByRole("button", { name: "Start over" }));
    await flush();
    await tick(300, 50);
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(wordsOf(lastStart(bar))).toBe("and set DEMO-16 to P2");
    expect(carriedLine()).toBe("Not carried: the turn above. This request does not include it.");
  } finally {
    bar.restore();
  }
});

test("words sent alone after a lost answer under an approved result name the turn above and the lost answer", async () => {
  const bar = openBar();
  loseSecondAnswer(bar);
  try {
    await madeThree(bar);
    await sendWords(bar, "and set DEMO-16 to P2");
    expect(screen.getByRole("button", { name: "Try again" })).toBeDefined();
    await sendWords(bar, "and set DEMO-17 to P2");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(wordsOf(lastStart(bar))).toBe("and set DEMO-17 to P2");
    expect(carriedLine()).toBe(
      "Not carried: the turn above and “and set DEMO-16 to P2”. This request does not include them."
    );
  } finally {
    bar.restore();
  }
});

test("words sent alone after a lost answer to a plan not approved name the plan's request and the lost answer", async () => {
  const bar = openBar();
  loseSecondAnswer(bar);
  try {
    await planSeen(bar);
    await sendWords(bar, "and DEMO-16 too");
    expect(screen.getByRole("button", { name: "Try again" })).toBeDefined();
    await sendWords(bar, "and DEMO-17 too");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(carriedLine()).toBe(
      `Not carried: “${ASKED}” and “and DEMO-16 too”. This request does not include them.`
    );
    expect(heard()).toEqual({ corrections: [], words: "and DEMO-17 too" });
  } finally {
    bar.restore();
  }
});

test("Try again and then Stop still says the plan you were reading is gone", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 2: "lose", 3: "keep" });
  try {
    await planSeen(bar);
    await sendWords(bar, "and DEMO-16 too");
    await act(async () => release());
    await flush();
    await tick(300, 50);
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    await stopNow(bar);
    expect(runView().querySelector("[data-plan-end]")?.textContent).toContain(
      "The plan you were reading is gone"
    );
    await act(async () => release());
    await flush();
    await tick(300, 50);
  } finally {
    release();
    bar.restore();
  }
});

test("Undo on an earlier result keeps every turn of its heading", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-2/plan-review", () =>
    changePlan(
      threeRows.map((row) => ({ ...row, state: "approved" as const })),
      { run: "run-2", state: "approved" }
    )
  );
  bar.answers.set("PUT /api/v2/going-runs/run-2/reversal", () => ({ lines: [], run: "run-2" }));
  try {
    await planSeen(bar);
    await sendWords(bar, "and DEMO-16 too");
    await showPlan(bar, changePlan(threeRows, { run: "run-2" }), "run-2");
    await tick(700, 100);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    bar.runs.set("run-2", {
      ...runOf(bar, "run-2"),
      plan: changePlan(landed(threeRows), { run: "run-2", state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-2", "end", { offers: [], state: "done" });
    await sendWords(bar, "and DEMO-17 too");
    const headingAbove = () => {
      const earlier = runView().querySelector<HTMLElement>('[data-plan-earlier="run-2"]');
      if (earlier === null) throw new Error("the earlier result is not above the new turn");
      return {
        corrections: [...earlier.querySelectorAll("[data-plan-corrections] li")].map(
          (one) => one.textContent ?? ""
        ),
        words: earlier.querySelector("h2")?.textContent,
      };
    };
    expect(headingAbove()).toEqual({ corrections: ["and DEMO-16 too"], words: ASKED });
    const earlier = runView().querySelector<HTMLElement>('[data-plan-earlier="run-2"]');
    if (earlier === null) throw new Error("the earlier result is not above the new turn");
    await bar.user.click(within(earlier).getByRole("button", { name: "Undo" }));
    await flush();
    await tick(300, 50);
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-2/reversal")).toHaveLength(1);
    expect(headingAbove()).toEqual({ corrections: ["and DEMO-16 too"], words: ASKED });
  } finally {
    bar.restore();
  }
});

test("a first request lost and a request stopped while it waits are named, and the heading leaves them out", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 1: "lose" });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await flush();
    await stopNow(bar);
    await typeWords(bar, "set DEMO-16 to P2 as well");
    await bar.user.keyboard("{Enter}");
    await flush();
    await stopNow(bar);
    await sendWords(bar, "and DEMO-17 too");
    await act(async () => release());
    await flush();
    await tick(300, 50);
    expect(
      writes(bar, "POST", "/api/v2/going-runs").some(
        (body) => wordsOf(body) === "set DEMO-16 to P2 as well"
      )
    ).toBe(false);
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(carriedLine()).toBe(
      `Not carried: “${ASKED}” and “set DEMO-16 to P2 as well”. This request does not include them.`
    );
    expect(heard()).toEqual({ corrections: [], words: "and DEMO-17 too" });
  } finally {
    release();
    bar.restore();
  }
});

async function lostThenCarried(bar: Bar, release: () => void): Promise<void> {
  await planSeen(bar);
  await stopHeld(bar, "and DEMO-16 too", release);
  await sendWords(bar, "and DEMO-17 too");
  await showPlan(bar, changePlan(threeRows, { run: "run-2" }), "run-2");
  await tick(700, 100);
  expect(carriedLine()).toBe("Not carried: “and DEMO-16 too”. This request does not include it.");
}

test("a follow-up not carried and typed again after a later turn is carried, and no line names it", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 2: "lose" });
  try {
    await lostThenCarried(bar, release);
    await sendWords(bar, "and DEMO-16 too");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-2");
    expect(carriedLine()).toBeNull();
    expect(heard()).toEqual({ corrections: ["and DEMO-17 too", "and DEMO-16 too"], words: ASKED });
  } finally {
    release();
    bar.restore();
  }
});

test("a follow-up not carried and typed again after the bar closes and opens is carried, and no line names it", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 2: "lose" });
  try {
    await lostThenCarried(bar, release);
    bar.reopen();
    await flush();
    await openKept(bar);
    expect(carriedLine()).toBe("Not carried: “and DEMO-16 too”. This request does not include it.");
    await sendWords(bar, "and DEMO-16 too");
    expect(carriedLine()).toBeNull();
    expect(heard()).toEqual({ corrections: ["and DEMO-17 too", "and DEMO-16 too"], words: ASKED });
  } finally {
    release();
    bar.restore();
  }
});

test("a first request left out of words sent alone and typed again is carried, and the line names only the lost answer", async () => {
  const bar = openBar();
  loseSecondAnswer(bar);
  try {
    await planSeen(bar);
    await sendWords(bar, "and DEMO-16 too");
    await sendWords(bar, "and DEMO-17 too");
    expect(carriedLine()).toBe(
      `Not carried: “${ASKED}” and “and DEMO-16 too”. This request does not include them.`
    );
    await showPlan(bar, changePlan(threeRows, { run: "run-3" }), "run-3");
    await tick(700, 100);
    await sendWords(bar, ASKED);
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-3");
    expect(carriedLine()).toBe("Not carried: “and DEMO-16 too”. This request does not include it.");
    expect(heard()).toEqual({ corrections: [ASKED], words: "and DEMO-17 too" });
  } finally {
    bar.restore();
  }
});

test("a first request typed again while a stopped request waits is carried once it is lost, and the stopped request is never sent", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 1: "lose" });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await flush();
    await stopNow(bar);
    await typeWords(bar, "set DEMO-16 to P2 as well");
    await bar.user.keyboard("{Enter}");
    await flush();
    await stopNow(bar);
    await sendWords(bar, ASKED);
    await act(async () => release());
    await flush();
    await tick(300, 50);
    expect(
      writes(bar, "POST", "/api/v2/going-runs").some(
        (body) => wordsOf(body) === "set DEMO-16 to P2 as well"
      )
    ).toBe(false);
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(carriedLine()).toBe(
      "Not carried: “set DEMO-16 to P2 as well”. This request does not include it."
    );
    expect(heard()).toEqual({ corrections: [], words: ASKED });
  } finally {
    release();
    bar.restore();
  }
});

test("the request typed again after Dispatch lost its run is carried, and no line names it", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    bar.readFault.current = new ApiError(404, { code: "RUN_NOT_FOUND", error: "no such run" });
    await give(bar, "run-1", "row", { plan: 1, row: 0 });
    expect(runView().textContent).toContain("Dispatch can no longer show this.");
    bar.readFault.current = undefined;
    await sendWords(bar, ASKED);
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(carriedLine()).toBeNull();
    expect(heard()).toEqual({ corrections: [], words: ASKED });
  } finally {
    bar.restore();
  }
});

test("the request typed again after a lost answer, and sent alone, is carried, and the line names only the lost answer", async () => {
  const bar = openBar();
  loseSecondAnswer(bar);
  try {
    await planSeen(bar);
    await sendWords(bar, "and DEMO-16 too");
    await sendWords(bar, ASKED);
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(carriedLine()).toBe("Not carried: “and DEMO-16 too”. This request does not include it.");
    expect(heard()).toEqual({ corrections: [], words: ASKED });
  } finally {
    bar.restore();
  }
});

async function stopWaiting(bar: Bar, words: string): Promise<void> {
  await typeWords(bar, words);
  await bar.user.keyboard("{Enter}");
  await flush();
  await stopNow(bar);
}

test("a lost request typed again behind two stops, the second stopped while it waits, is the heading and the other two are named", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 1: "lose", 2: "lose" });
  try {
    await stopHeld(bar, ASKED, release);
    await stopWaiting(bar, "set DEMO-16 to P2 as well");
    await stopWaiting(bar, "and DEMO-17 too");
    await sendWords(bar, ASKED);
    await act(async () => release());
    await flush();
    await tick(300, 50);
    expect(
      writes(bar, "POST", "/api/v2/going-runs").some((body) => wordsOf(body) === "and DEMO-17 too")
    ).toBe(false);
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(carriedLine()).toBe(
      "Not carried: “set DEMO-16 to P2 as well” and “and DEMO-17 too”. This request does not include them."
    );
    expect(heard()).toEqual({ corrections: [], words: ASKED });
  } finally {
    release();
    bar.restore();
  }
});

test("a lost request typed again behind two stopped and lost ones is the heading alone", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 1: "lose", 2: "lose", 3: "lose" });
  try {
    await stopHeld(bar, ASKED, release);
    await stopWaiting(bar, "set DEMO-16 to P2 as well");
    await stopWaiting(bar, "and DEMO-17 too");
    await sendWords(bar, ASKED);
    await act(async () => release());
    await flush();
    await tick(300, 50);
    await act(async () => release());
    await flush();
    await tick(300, 50);
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBeUndefined();
    expect(carriedLine()).toBe(
      "Not carried: “set DEMO-16 to P2 as well” and “and DEMO-17 too”. This request does not include them."
    );
    expect(heard()).toEqual({ corrections: [], words: ASKED });
  } finally {
    release();
    bar.restore();
  }
});

test("words lost at a stop stay named when only an earlier turn carries the same words", async () => {
  const bar = openBar();
  const release = holdPosts(bar, { 3: "lose" });
  try {
    await planSeen(bar);
    await sendWords(bar, "and DEMO-16 too");
    await stopHeld(bar, ASKED, release);
    await sendWords(bar, "and DEMO-17 too");
    expect(Reflect.get(lastStart(bar) as object, "continues")).toBe("run-2");
    expect(carriedLine()).toBe(`Not carried: “${ASKED}”. This request does not include it.`);
    expect(heard()).toEqual({ corrections: ["and DEMO-16 too", "and DEMO-17 too"], words: ASKED });
  } finally {
    release();
    bar.restore();
  }
});

test("a correction keeps the Undo of a change made before the plan waited again", async () => {
  const bar = openBar();
  const rows: PlanRow[] = [planRow(0), planRow(1, { issue: "DEMO-16", item: "DEMO-16" })];
  bar.answers.set(`PUT ${REVIEW}`, () =>
    changePlan(
      rows.map((row) => ({ ...row, state: "approved" as const })),
      { state: "approved" }
    )
  );
  bar.answers.set(`PUT ${stateOf("run-1")}`, () => {
    const ended = {
      ...runOf(bar, "run-1"),
      state: "stopped" as const,
      stop_reason: "STOPPED: its person stopped it",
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
    await tick(700, 100);
    await typeWords(bar, "and DEMO-17 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    const earlier = runView().querySelector<HTMLElement>('[data-plan-earlier="run-1"]');
    if (earlier === null) throw new Error("the run that made a change left the results");
    expect(within(earlier).getByRole("button", { name: "Undo" })).toBeDefined();
  } finally {
    bar.restore();
  }
});

test("an ended run's question comes from its read when the stream gave none", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), reply: QUESTION, state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(runView().textContent).toContain(QUESTION);
  } finally {
    bar.restore();
  }
});

const STOP_NOT_CONFIRMED =
  "Dispatch did not confirm the stop. If the run goes on to a plan, nothing changes until you approve it.";

async function stopBeforeTheNumber(bar: Bar, answer: () => Promise<unknown>): Promise<() => void> {
  const held = Promise.withResolvers<void>();
  bar.answers.set("POST /api/v2/going-runs", async () => {
    await held.promise;
    return answer();
  });
  await typeWords(bar, ASKED);
  await bar.user.keyboard("{Enter}");
  await flush();
  await bar.user.click(screen.getByRole("button", { name: "Stop" }));
  await flush();
  return () => held.resolve();
}

test("a stop before the run has its number whose stop Dispatch did not confirm says so, and keeps the run in the list", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  bar.answers.set(`PUT ${stateOf("run-1")}`, () => {
    throw new TypeError("Failed to fetch");
  });
  try {
    const release = await stopBeforeTheNumber(bar, async () => starts({ words: ASKED }));
    await act(async () => release());
    await flush();
    await tick(300, 50);
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    expect(end?.textContent).toContain(STOP_NOT_CONFIRMED);
    expect(end?.textContent).not.toContain("Stopped");
    bar.reopen();
    await flush();
    expect(keptLines().map((line) => line.textContent)).toEqual([
      expect.stringContaining(`“${ASKED}”`),
    ]);
  } finally {
    bar.restore();
  }
});

test("a stop before the run has its number that Dispatch did not confirm says, in Auto-review, that changes which pass review may be made", async () => {
  const bar = openBar({ approvalMode: () => Promise.resolve({ mode: "auto_review" }) });
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  bar.answers.set(`PUT ${stateOf("run-1")}`, () => {
    throw new TypeError("Failed to fetch");
  });
  try {
    await flush();
    const release = await stopBeforeTheNumber(bar, async () =>
      starts({ mode: "auto_review", words: ASKED })
    );
    await act(async () => release());
    await flush();
    await tick(300, 50);
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    expect(end?.textContent).toContain(
      "Dispatch did not confirm the stop. If the run goes on, Auto-review makes the changes that pass review without asking you."
    );
    expect(end?.textContent).not.toContain("until you approve it");
  } finally {
    bar.restore();
  }
});

test("a stop before the run has its number whose start answer was lost does not say Stopped", async () => {
  const bar = openBar();
  try {
    const release = await stopBeforeTheNumber(bar, async () => {
      throw new TypeError("Failed to fetch");
    });
    await act(async () => release());
    await flush();
    await tick(300, 50);
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    expect(end?.textContent).toContain(STOP_NOT_CONFIRMED);
    expect(end?.textContent).not.toContain("Stopped");
  } finally {
    bar.restore();
  }
});

test("the choices of a run that is gone leave the tab, and a fresh conversation does not name them", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    const title = within(runView()).getByRole("textbox", { name: NEW_TITLE });
    await bar.user.clear(title);
    await bar.user.type(title, "Hidden harbour");
    expect(keptChoices("run-1")).toBeDefined();
    bar.runs.delete("run-1");
    bar.answers.set("POST /api/v2/going-runs", (body) => {
      const made = changeRun({ id: "run-2", words: wordsOf(body) });
      bar.runs.set("run-2", made);
      return made;
    });
    await give(bar, "run-1", "row", {});
    expect(runView().textContent).toContain("Dispatch can no longer show this.");
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    await showPlan(bar, changePlan([planRow(0)], { run: "run-2" }), "run-2");
    await tick(700, 100);
    expect(runView().textContent).not.toContain("Hidden harbour");
    expect(keptChoices("run-1")).toBeUndefined();
  } finally {
    bar.restore();
  }
});

test("a follow-up that waited for a stop that failed comes back before the words typed after it", async () => {
  const bar = openBar();
  const held = Promise.withResolvers<void>();
  try {
    await planSeen(bar);
    bar.answers.set(`PUT ${stateOf("run-1")}`, async () => {
      await held.promise;
      throw new ApiError(409, { code: "GOING_RUN_BUSY", error: "the run could not stop now" });
    });
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    await typeWords(bar, "and DEMO-17 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    await act(async () => held.resolve());
    await flush();
    expect(box().value).toBe("and DEMO-16 too\nand DEMO-17 too");
  } finally {
    held.resolve();
    bar.restore();
  }
});

async function answeredInBar(bar: Bar, run: string, text: string): Promise<void> {
  await give(bar, run, "reply", { text });
  bar.runs.set(run, { ...runOf(bar, run), state: "done" });
  await give(bar, run, "end", { offers: [], state: "done" });
}

test("the bar's header names the conversation by its first question on one line, then History, New, a pin to keep it at the side, and Close", async () => {
  const bar = openBar();
  try {
    await startRun(bar, "close this");
    await answeredInBar(bar, "run-1", "Two are open.");
    await bar.user.click(box());
    await bar.user.paste("which waits longest");
    await bar.user.keyboard("{Enter}");
    await flush();
    const head = document.querySelector<HTMLElement>("[data-plan-head]");
    if (head === null) throw new Error("the bar has no header");
    const title = within(head).getByRole("heading", { level: 2 });
    expect(title.textContent).toBe("close this");
    expect(title.getAttribute("title")).toBe("close this");
    expect(title.className.split(" ")).toContain("truncate");
    expect(
      within(head)
        .getAllByRole("button")
        .map((one) => one.getAttribute("aria-label") ?? one.textContent)
    ).toEqual(["History", "New conversation", "Keep at the side", "Close"]);
    expect(
      within(head).getByRole("button", { name: "Keep at the side" }).querySelector("svg")
    ).not.toBeNull();
  } finally {
    bar.restore();
  }
});

test("New in the bar's header brings the search back with an empty box, and the run goes on as a kept line", async () => {
  const bar = openBar();
  try {
    await startRun(bar, "close this");
    await give(bar, "run-1", "call", { label: "Reading DEMO-15" });
    await bar.user.click(screen.getByRole("button", { name: "New conversation" }));
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(box().value).toBe("");
    expect(box().placeholder).toBe("Search or say what to change…");
    expect(document.activeElement).toBe(box());
    expect(bar.sent.filter((one) => one.method === "PUT")).toEqual([]);
    expect(keptLines()[0]?.textContent).toContain("close this");
  } finally {
    bar.restore();
  }
});
