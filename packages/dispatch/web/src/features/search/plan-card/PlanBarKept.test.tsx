import {
  afterEach,
  beforeAll,
  beforeEach,
  expect,
  jest,
  setSystemTime,
  spyOn,
  test,
} from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { ApiError, api } from "../../../api/client";
import { issue as issueFixture } from "../../margin/margin-fixture";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { CONVERSATION_GONE } from "../history/history-route";
import { askOpenRun, forgetOpenAsk, openRunAsked } from "../open-ask";
import {
  ASKED,
  answered,
  astrolabe,
  type Bar,
  box,
  flush,
  give,
  openBar,
  PAGE,
  planFoot,
  planSeen,
  runOf,
  runsStarted,
  runView,
  showPlan,
  startRun,
  threeRows,
  ticks,
  typeWords,
  writes,
} from "./plan-bar-fixture";
import { changePlan, changeRun } from "./plan-fixture";
import type { ChangeRun } from "./run-api";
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
  forgetOpenAsk();
});

const REVIEW = "/api/v2/going-runs/run-1/plan-review";
const LOST = "Lost the connection to Dispatch";

function lostLine(): Element | null {
  return runView().querySelector("[data-plan-lost]");
}

function keptLine(): HTMLElement | null {
  return screen.queryByTestId("kept-run");
}

test("the bar opened again on a waiting plan's page gives search, with the plan one press away", async () => {
  const bar = openBar({ hits: [astrolabe] });
  try {
    await planSeen(bar);
    bar.reopen();
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(keptLine()?.textContent).toContain(`“${ASKED}”`);
    await typeWords(bar, "astrolabe history");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toEqual([]);
    expect(runsStarted(bar)).toHaveLength(1);
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("Open on the kept line shows the waiting plan again", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    bar.reopen();
    await flush();
    await bar.user.click(within(keptLine() ?? document.body).getByRole("button", { name: "Open" }));
    await flush();
    expect(screen.getByRole("region", { name: "Plan" }).textContent).toContain(
      "File 1 issue and change DEMO-15"
    );
    expect(ticks()).toHaveLength(3);
  } finally {
    bar.restore();
  }
});

test("a result Undo can reverse stays one press away after the bar closes", async () => {
  const bar = openBar();
  const approved = threeRows.map((row) => ({ ...row, state: "approved" as const }));
  bar.answers.set(`PUT ${REVIEW}`, () => changePlan(approved, { state: "approved" }));
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        approved.map((row) => ({ ...row, state: "done" as const })),
        { state: "done" }
      ),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    bar.reopen();
    await flush();
    expect(keptLine()?.textContent).toContain(`Made 3 changes: “${ASKED}”`);
    await bar.user.click(within(keptLine() ?? document.body).getByRole("button", { name: "Open" }));
    await flush();
    expect(within(planFoot()).getByRole("button", { name: "Undo" })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("a kept run shows only to the person who started it", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    bar.reopen({ login: "ben@example.com" });
    await flush();
    expect(keptLine()).toBeNull();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(box().value).toBe("");
    expect(document.body.textContent).not.toContain(ASKED);
    bar.reopen({ login: "ana@example.com" });
    await flush();
    expect(keptLine()?.textContent).toContain(ASKED);
  } finally {
    bar.restore();
  }
});

test("a follow-up on a kept plan opened on another page keeps the page it was made on", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await showPlan(bar, changePlan(threeRows));
    await tick(700, 100);
    bar.reopen({ path: "/issues/DEMO-99" });
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Open" }));
    await flush();
    await typeWords(bar, "and make it P0");
    await bar.user.keyboard("{Enter}");
    await flush();
    const sent = bar.sent.filter(
      (one) => one.method === "POST" && one.path === "/api/v2/going-runs"
    );
    expect(sent).toHaveLength(2);
    const context = Reflect.get(sent[1]?.body as object, "context");
    expect(context).toEqual(Reflect.get(sent[0]?.body as object, "context"));
  } finally {
    bar.restore();
  }
});

test("a follow-up on an earlier result of a conversation starts a new request instead of refusing", async () => {
  const bar = openBar();
  let first = true;
  bar.answers.set("POST /api/v2/going-runs", (body) => {
    const words = typeof body === "object" && body !== null ? Reflect.get(body, "words") : "";
    const continues =
      typeof body === "object" && body !== null ? Reflect.get(body, "continues") : undefined;
    if (continues !== undefined && !first) {
      throw new ApiError(409, {
        code: "GOING_RUN_NOT_LATEST",
        error: "continue the conversation from its newest run",
      });
    }
    first = false;
    const id = `run-${bar.runs.size + 1}`;
    const made = changeRun({ id, words: typeof words === "string" ? words : "" });
    bar.runs.set(id, made);
    return made;
  });
  try {
    await startRun(bar);
    await showPlan(bar, changePlan(threeRows));
    await tick(700, 100);
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    const sent = bar.sent.filter(
      (one) => one.method === "POST" && one.path === "/api/v2/going-runs"
    );
    expect(sent.map((one) => Reflect.get(one.body as object, "continues"))).toEqual([
      undefined,
      "run-1",
      undefined,
    ]);
    expect(runView().textContent).not.toContain("newest run");
    const heading = runView().querySelector<HTMLElement>("[data-plan-turn]");
    expect(heading?.querySelector("h2")?.textContent).toBe("and DEMO-16 too");
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toBe(
      `Not carried: “${ASKED}”. This request does not include it.`
    );
  } finally {
    bar.restore();
  }
});

test("a kept line names the request alone while its run can still move on, and its result when it ends", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await showPlan(bar, changePlan(threeRows));
    await tick(700, 100);
    bar.reopen();
    await flush();
    expect(keptLine()?.textContent).toBe(`“${ASKED}”Open`);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        threeRows.map((row) => ({ ...row, state: "done" as const })),
        { state: "done" }
      ),
      state: "done",
      undoable: true,
    });
    bar.reopen({ forgetReads: true });
    await flush();
    expect(keptLine()?.textContent).toContain(`Made 3 changes: “${ASKED}”`);
  } finally {
    bar.restore();
  }
});

async function keptLeadAfter(shape: Partial<ChangeRun>): Promise<string | undefined> {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.reopen();
    await flush();
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), ...shape });
    bar.reopen({ forgetReads: true });
    await flush();
    return keptLine()?.textContent ?? undefined;
  } finally {
    bar.restore();
    resetKeptRun();
  }
}

test("a kept line says Failed for a run that failed, and Stopped for one that stopped", async () => {
  expect(
    await keptLeadAfter({ state: "failed", stop_reason: "AGENT_KILLED: the agent process ended" })
  ).toBe(`Failed: “${ASKED}”OpenHide`);
  expect(
    await keptLeadAfter({ state: "stopped", stop_reason: "TIME_BUDGET: the run used its time" })
  ).toBe(`Stopped: “${ASKED}”OpenHide`);
});

test("a kept line says Answered for a question Dispatch answered, and A question for you for a question Dispatch asks", async () => {
  expect(await keptLeadAfter({ line: "ask", state: "done" })).toBe(`Answered: “${ASKED}”Open`);
  expect(await keptLeadAfter({ line: "do", state: "done" })).toBe(
    `A question for you: “${ASKED}”Open`
  );
});

test("the box names only what this server can do", async () => {
  for (const [shape, words] of [
    [{ asks: true, canChange: true }, "Search or ask…"],
    [{ asks: false, canAnswer: true, canChange: true }, "Search or say what to change…"],
    [{ asks: false, canChange: false }, "Search…"],
  ] as const) {
    const bar = openBar(shape);
    try {
      await flush();
      expect(box().getAttribute("placeholder")).toBe(words);
    } finally {
      bar.restore();
    }
  }
});

test("a kept run is offered on every page of the tab", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    bar.reopen({ path: "/projects/DEMO/board" });
    await flush();
    expect(keptLine()?.textContent).toContain(`“${ASKED}”`);
    bar.reopen({ path: PAGE });
    await flush();
    expect(keptLine()?.textContent).toContain(`“${ASKED}”`);
  } finally {
    bar.restore();
  }
});

test("a failed read keeps the card, says the connection was lost, and reads again until Undo comes back", async () => {
  const bar = openBar();
  const approved = threeRows.map((row) => ({ ...row, state: "approved" as const }));
  bar.answers.set(`PUT ${REVIEW}`, () => changePlan(approved, { state: "approved" }));
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    bar.readFault.current = new TypeError("Failed to fetch");
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        approved.map((row) => ({ ...row, state: "done" as const })),
        { state: "done" }
      ),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    await tick(2000, 200);
    expect(lostLine()?.textContent).toContain(LOST);
    expect(screen.getByRole("region", { name: "Plan" })).toBeTruthy();
    bar.readFault.current = undefined;
    await tick(35_000, 1000);
    expect(lostLine()).toBeNull();
    expect(runView().textContent).not.toContain(LOST);
    expect(within(planFoot()).getByRole("button", { name: "Undo" })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("a run read that Dispatch refuses or is too busy to answer says so, not that the connection was lost", async () => {
  for (const [status, code, words] of [
    [403, "FORBIDDEN", "Dispatch refused to show this change. Trying again…"],
    [429, "RATE_LIMITED", "Dispatch is busy. Trying again…"],
    [503, "UNAVAILABLE", "Dispatch is busy. Trying again…"],
  ] as const) {
    const bar = openBar();
    try {
      await planSeen(bar);
      bar.readFault.current = new ApiError(status, { code, error: "not now" });
      await give(bar, "run-1", "row", { plan: 1, row: 0 });
      await tick(2000, 200);
      expect(lostLine()?.textContent).toBe(words);
      expect(runView().textContent).not.toContain(LOST);
      bar.reopen({ forgetReads: true });
      await tick(2000, 200);
      expect(keptLine()?.textContent).toContain(`“${ASKED}” · ${words}`);
    } finally {
      bar.restore();
      resetKeptRun();
    }
  }
});

test("a stream that drops while Dispatch cannot be read is opened again", async () => {
  const bar = openBar();
  const opened = () =>
    bar.streams.filter((one) => one.path === "/api/v2/going-runs/run-1/events").length;
  try {
    await planSeen(bar);
    expect(opened()).toBe(1);
    bar.readFault.current = new TypeError("Failed to fetch");
    const [stream] = bar.streams;
    stream?.drop();
    await tick(2000, 200);
    expect(runView().textContent).toContain(LOST);
    bar.readFault.current = undefined;
    await tick(35_000, 1000);
    expect(opened()).toBeGreaterThan(1);
    expect(runView().textContent).not.toContain(LOST);
  } finally {
    bar.restore();
  }
});

test("only a run Dispatch no longer has ends in the bar, and it is not offered or read again", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    bar.readFault.current = new ApiError(404, { code: "RUN_NOT_FOUND", error: "no such run" });
    await give(bar, "run-1", "row", { plan: 1, row: 0 });
    expect(runView().textContent).toContain(CONVERSATION_GONE);
    const readsBefore = bar.reads.length;
    bar.reopen();
    await flush();
    expect(keptLine()).toBeNull();
    expect(bar.reads.length).toBe(readsBefore);
  } finally {
    bar.restore();
  }
});

async function failedRun(bar: Bar): Promise<void> {
  await startRun(bar);
  bar.runs.set("run-1", {
    ...runOf(bar, "run-1"),
    finished_at: new Date().toISOString(),
    state: "failed",
    stop_reason: "MODEL_FAILED: the model service did not answer",
  });
  await give(bar, "run-1", "end", { reason: "MODEL_FAILED", state: "failed" });
  expect(runView().querySelector("[data-plan-end]")?.getAttribute("data-plan-end")).toBe("failed");
}

test("a failed run stays on the kept line after the card showed it, until the person hides it", async () => {
  const bar = openBar();
  try {
    await failedRun(bar);
    bar.reopen();
    await flush();
    expect(keptLine()?.textContent).toContain(`Failed: “${ASKED}”`);
    await bar.user.click(within(keptLine() ?? document.body).getByRole("button", { name: "Open" }));
    await flush();
    expect(runView().querySelector("[data-plan-end]")?.getAttribute("data-plan-end")).toBe(
      "failed"
    );
    bar.reopen();
    await flush();
    expect(keptLine()?.textContent).toContain(`Failed: “${ASKED}”`);
    await bar.user.click(within(keptLine() ?? document.body).getByRole("button", { name: "Hide" }));
    await flush();
    expect(keptLine()).toBeNull();
    bar.reopen();
    await flush();
    expect(keptLine()).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a failed run leaves the kept line 7 days after it failed", async () => {
  const bar = openBar();
  try {
    await failedRun(bar);
    bar.reopen();
    await flush();
    expect(keptLine()).not.toBeNull();
    setSystemTime(Date.now() + 7 * 24 * 60 * 60 * 1000);
    bar.reopen({ forgetReads: true });
    await flush();
    expect(keptLine()).toBeNull();
  } finally {
    setSystemTime();
    bar.restore();
  }
});

test("a run Escape stops before Dispatch gives its id is stopped once the id comes", async () => {
  const bar = openBar();
  const made = Promise.withResolvers<void>();
  bar.answers.set("POST /api/v2/going-runs", () =>
    made.promise.then(() => {
      const run = changeRun({ id: "run-1", words: ASKED });
      bar.runs.set("run-1", run);
      return run;
    })
  );
  try {
    await startRun(bar);
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(box().value).toBe(ASKED);
    made.resolve();
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toEqual([{ state: "stopped" }]);
    expect(screen.queryByTestId("plan-run")).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a chip on the page opens the run it names, not the list of kept runs", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    bar.reopen();
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    act(() => {
      askOpenRun("run-1", "bar");
    });
    await flush();
    expect(screen.getByRole("region", { name: "Plan" }).textContent).toContain(
      "File 1 issue and change DEMO-15"
    );
    expect(openRunAsked("bar")).toBeUndefined();
  } finally {
    bar.restore();
  }
});

test("a chip opens the whole conversation: the earlier turn keeps its question and its answer, and the head names the first question", async () => {
  const bar = openBar();
  const first = "set DEMO-9 to P2";
  try {
    await startRun(bar, first);
    await answered(bar, "run-1", "DEMO-9 is P2 already.");
    await flush();
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await flush();
    await showPlan(bar, changePlan(threeRows), "run-2");
    await tick(700, 100);
    bar.reopen();
    await flush();
    act(() => {
      askOpenRun("run-2", "bar");
    });
    await flush();
    const earlier = runView().querySelector<HTMLElement>('[data-plan-earlier="run-1"]');
    expect(earlier?.textContent).toContain(first);
    expect(earlier?.textContent).toContain("DEMO-9 is P2 already.");
    const now = [...runView().querySelectorAll<HTMLElement>("[data-plan-turn]")].filter(
      (turn) => turn.closest("[data-plan-earlier]") === null
    );
    expect(now.map((turn) => turn.querySelector("h2")?.textContent)).toEqual([ASKED]);
    expect(document.querySelector("[data-plan-head] h2")?.textContent).toBe(first);
  } finally {
    bar.restore();
  }
});

test("a chip naming a run the person does not keep opens nothing", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    bar.reopen();
    await flush();
    act(() => {
      askOpenRun("run-9", "bar");
    });
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(keptLine()).not.toBeNull();
  } finally {
    bar.restore();
  }
});

test("a follow-up refused as not the latest after another kept run was opened leaves that opened run in view", async () => {
  const bar = openBar();
  const first = "set DEMO-9 to P2";
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  try {
    await startRun(bar, first);
    await answered(bar, "run-1", "DEMO-9 is P2 already.");
    bar.reopen();
    await flush();
    await startRun(bar, ASKED);
    await answered(bar, "run-2", "Two are open.");
    const held = Promise.withResolvers<void>();
    bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
      if (Reflect.get(body as object, "continues") === "run-2") {
        await held.promise;
        throw new ApiError(409, { code: "GOING_RUN_NOT_LATEST", error: "not the latest run" });
      }
      return starts(body);
    });
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    act(() => {
      askOpenRun("run-1", "bar");
    });
    await flush();
    expect(document.querySelector("[data-plan-head] h2")?.textContent, "opened").toBe(first);
    await act(async () => held.resolve());
    await flush();
    await tick(300, 50);
    expect(document.querySelector("[data-plan-head] h2")?.textContent, "after the refusal").toBe(
      first
    );
  } finally {
    bar.restore();
  }
});

test("a follow-up refused as not the latest after another kept run was opened waits as the draft of the run it followed", async () => {
  const bar = openBar();
  const first = "set DEMO-9 to P2";
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  try {
    await startRun(bar, first);
    await answered(bar, "run-1", "DEMO-9 is P2 already.");
    bar.reopen();
    await flush();
    await startRun(bar, ASKED);
    await answered(bar, "run-2", "Two are open.");
    const held = Promise.withResolvers<void>();
    bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
      if (Reflect.get(body as object, "continues") === "run-2") {
        await held.promise;
        throw new ApiError(409, { code: "GOING_RUN_NOT_LATEST", error: "not the latest run" });
      }
      return starts(body);
    });
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    act(() => {
      askOpenRun("run-1", "bar");
    });
    await flush();
    await act(async () => held.resolve());
    await flush();
    await tick(300, 50);
    act(() => {
      askOpenRun("run-2", "bar");
    });
    await flush();
    expect(document.querySelector("[data-plan-head] h2")?.textContent).toBe(ASKED);
    expect(box().value).toBe("and DEMO-16 too");
  } finally {
    bar.restore();
  }
});

test("a follow-up whose run Dispatch deleted, refused after another kept run was opened, waits in the bar's box", async () => {
  const bar = openBar();
  const first = "set DEMO-9 to P2";
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  try {
    await startRun(bar, first);
    await answered(bar, "run-1", "DEMO-9 is P2 already.");
    bar.reopen();
    await flush();
    await startRun(bar, ASKED);
    await answered(bar, "run-2", "Two are open.");
    const held = Promise.withResolvers<void>();
    bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
      if (Reflect.get(body as object, "continues") === "run-2") {
        await held.promise;
        throw new ApiError(404, { code: "GOING_RUN_NOT_FOUND", error: "The run was not found." });
      }
      return starts(body);
    });
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    act(() => {
      askOpenRun("run-1", "bar");
    });
    await flush();
    await act(async () => held.resolve());
    await flush();
    await tick(300, 50);
    expect(document.querySelector("[data-plan-head] h2")?.textContent).toBe(first);
    bar.reopen();
    await flush();
    expect(box().value).toBe("and DEMO-16 too");
  } finally {
    bar.restore();
  }
});

test("a follow-up whose start is lost after another kept run was opened waits as the draft of the run it followed", async () => {
  const bar = openBar();
  const first = "set DEMO-9 to P2";
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  try {
    await startRun(bar, first);
    await answered(bar, "run-1", "DEMO-9 is P2 already.");
    bar.reopen();
    await flush();
    await startRun(bar, ASKED);
    await answered(bar, "run-2", "Two are open.");
    const held = Promise.withResolvers<void>();
    bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
      if (Reflect.get(body as object, "continues") === "run-2") {
        await held.promise;
        throw new TypeError("Failed to fetch");
      }
      return starts(body);
    });
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    act(() => {
      askOpenRun("run-1", "bar");
    });
    await flush();
    await act(async () => held.resolve());
    await flush();
    await tick(300, 50);
    act(() => {
      askOpenRun("run-2", "bar");
    });
    await flush();
    expect(document.querySelector("[data-plan-head] h2")?.textContent).toBe(ASKED);
    expect(box().value).toBe("and DEMO-16 too");
  } finally {
    bar.restore();
  }
});

test("a first request whose start is lost after a kept run was opened waits in the bar's box", async () => {
  const bar = openBar();
  const first = "set DEMO-9 to P2";
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  try {
    await startRun(bar, first);
    await answered(bar, "run-1", "DEMO-9 is P2 already.");
    bar.reopen();
    await flush();
    const held = Promise.withResolvers<void>();
    bar.answers.set("POST /api/v2/going-runs", async () => {
      await held.promise;
      throw new TypeError("Failed to fetch");
    });
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await flush();
    act(() => {
      askOpenRun("run-1", "bar");
    });
    await flush();
    await act(async () => held.resolve());
    await flush();
    await tick(300, 50);
    expect(document.querySelector("[data-plan-head] h2")?.textContent).toBe(first);
    bar.reopen();
    await flush();
    expect(box().value).toBe(ASKED);
  } finally {
    bar.restore();
  }
});

test("an open run's chip names the run's own place, offers no wider one, and its follow-up goes there", async () => {
  const getIssue = spyOn(api, "getIssue").mockImplementation(async (key: string) => ({
    ...issueFixture,
    key,
    number: Number(key.split("-")[1]),
    project: "DEMO",
  }));
  const bar = openBar();
  try {
    bar.reopen({ path: "/issues/DEMO-7" });
    await flush();
    expect(screen.getByTestId("search-scope").textContent).toContain("DEMO-7");
    await planSeen(bar);
    bar.reopen({ path: "/issues/DEMO-9" });
    await flush();
    expect(screen.getByTestId("search-scope").textContent).toContain("DEMO-9");
    await bar.user.click(screen.getByRole("button", { name: "Open" }));
    await flush();
    expect(screen.getByTestId("search-scope").textContent).toContain("DEMO-7");
    expect(screen.queryByRole("button", { name: /whole project/u })).toBeNull();
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    const started = writes(bar, "POST", "/api/v2/going-runs");
    expect(Reflect.get(started.at(-1) as object, "context")).toEqual(
      expect.objectContaining({ issue: "DEMO-7" })
    );
  } finally {
    bar.restore();
    getIssue.mockRestore();
  }
});
