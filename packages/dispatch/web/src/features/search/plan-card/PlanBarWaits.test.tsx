import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { CONVERSATION_GONE } from "../history/history-route";
import {
  ASKED,
  type Bar,
  box,
  flush,
  give,
  openBar,
  planSeen,
  runOf,
  runView,
  startRun,
  typeWords,
  wordsOf,
  writes,
} from "./plan-bar-fixture";
import { runEnded } from "./run-api";
import { owesStop, resetKeptRun } from "./run-store";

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

const STARTS = "POST /api/v2/going-runs";
const STATE = "/api/v2/going-runs/run-1/state";
const WAITING = "set DEMO-16 to P2 as well";
const NOT_ENDED = "wait for the run to end or stop it before following up";

interface StopLine {
  down: boolean;
  hold: Promise<void> | undefined;
}

function started(bar: Bar): string[] {
  return writes(bar, "POST", "/api/v2/going-runs").map(wordsOf);
}

function startsOf(bar: Bar): (body: unknown) => unknown {
  const starts = bar.answers.get(STARTS);
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  return starts;
}

function refuseWhileRunning(bar: Bar): void {
  const starts = startsOf(bar);
  bar.answers.set(STARTS, (body: unknown) => {
    const continues = Reflect.get(body as object, "continues");
    if (typeof continues === "string" && !runEnded(runOf(bar, continues).state)) {
      throw new ApiError(409, { code: "GOING_RUN_NOT_ENDED", error: NOT_ENDED });
    }
    return starts(body);
  });
}

function holdFirstStart(bar: Bar): () => void {
  const starts = startsOf(bar);
  const held = Promise.withResolvers<void>();
  let posts = 0;
  bar.answers.set(STARTS, async (body: unknown) => {
    posts += 1;
    if (posts === 1) await held.promise;
    return starts(body);
  });
  return () => held.resolve();
}

function stopLine(bar: Bar): StopLine {
  const line: StopLine = { down: false, hold: undefined };
  bar.answers.set(`PUT ${STATE}`, async () => {
    if (line.hold !== undefined) await line.hold;
    if (line.down) throw new TypeError("Failed to fetch");
    const stopped = {
      ...runOf(bar, "run-1"),
      state: "stopped" as const,
      stop_reason: "STOPPED: its person stopped it",
    };
    bar.runs.set("run-1", stopped);
    return stopped;
  });
  return line;
}

async function press(name: string): Promise<void> {
  const scope = screen.queryByTestId("plan-run") ?? document.body;
  const found =
    within(scope).queryByRole("button", { name }) ?? screen.getByRole("button", { name });
  await act(async () => found.click());
  await flush();
}

async function send(bar: Bar, words: string): Promise<void> {
  await typeWords(bar, words);
  await bar.user.keyboard("{Enter}");
  await flush();
}

async function settle(release: () => void): Promise<void> {
  await act(async () => release());
  await flush();
  await tick(300, 50);
}

test("Continue after a stop whose calls failed sends that stop again before it continues the run", async () => {
  const bar = openBar();
  refuseWhileRunning(bar);
  const stop = stopLine(bar);
  stop.down = true;
  const release = holdFirstStart(bar);
  try {
    await send(bar, ASKED);
    await press("Stop");
    await send(bar, WAITING);
    await press("Stop");
    await settle(release);
    expect(writes(bar, "PUT", STATE)).toHaveLength(4);
    expect(started(bar)).toEqual([ASKED]);
    stop.down = false;
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    await act(async () => within(end).getByRole("button", { name: "Continue" }).click());
    await flush();
    await tick(300, 50);
    expect(writes(bar, "PUT", STATE)).toHaveLength(5);
    expect(writes(bar, "POST", "/api/v2/going-runs").at(-1)).toEqual(
      expect.objectContaining({ continues: "run-1", words: WAITING })
    );
    expect(started(bar)).toEqual([ASKED, WAITING]);
    expect(runView().textContent).not.toContain(NOT_ENDED);
    expect(runOf(bar, "run-2").words).toBe(WAITING);
  } finally {
    release();
    bar.restore();
  }
});

test("words sent after a Stop that failed stop the run once more, then continue it", async () => {
  const bar = openBar();
  refuseWhileRunning(bar);
  const stop = stopLine(bar);
  try {
    await startRun(bar);
    stop.down = true;
    await press("Stop");
    expect(writes(bar, "PUT", STATE)).toHaveLength(2);
    stop.down = false;
    await send(bar, WAITING);
    await tick(300, 50);
    expect(writes(bar, "PUT", STATE)).toHaveLength(3);
    expect(started(bar)).toEqual([ASKED, WAITING]);
    expect(runOf(bar, "run-2").words).toBe(WAITING);
  } finally {
    bar.restore();
  }
});

test("Escape while a follow-up waits for the run's stop closes the card, never sends the follow-up, and gives its words back to the box", async () => {
  const bar = openBar();
  const stop = stopLine(bar);
  const held = Promise.withResolvers<void>();
  try {
    await planSeen(bar);
    stop.hold = held.promise;
    await send(bar, WAITING);
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    await settle(() => held.resolve());
    expect(started(bar)).toEqual([ASKED]);
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(box().value).toBe(WAITING);
  } finally {
    held.resolve();
    bar.restore();
  }
});

test("closing the bar while a follow-up waits for the run's stop never sends the follow-up", async () => {
  const bar = openBar();
  const stop = stopLine(bar);
  const held = Promise.withResolvers<void>();
  try {
    await startRun(bar);
    stop.hold = held.promise;
    await send(bar, WAITING);
    bar.reopen();
    await flush();
    await settle(() => held.resolve());
    expect(started(bar)).toEqual([ASKED]);
    expect(screen.queryByTestId("plan-run")).toBeNull();
  } finally {
    held.resolve();
    bar.restore();
  }
});

test("Stop while a follow-up waits for the stop a failed Stop owes sends no follow-up and gives its words back to the box", async () => {
  const bar = openBar();
  const stop = stopLine(bar);
  const held = Promise.withResolvers<void>();
  try {
    await startRun(bar);
    stop.down = true;
    await press("Stop");
    stop.down = false;
    stop.hold = held.promise;
    await send(bar, WAITING);
    await press("Stop");
    await settle(() => held.resolve());
    expect(started(bar)).toEqual([ASKED]);
    expect(box().value).toBe(WAITING);
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    expect(started(bar)).toEqual([ASKED, WAITING]);
  } finally {
    held.resolve();
    bar.restore();
  }
});

async function continueAfterFailedStops(bar: Bar, stop: StopLine): Promise<() => void> {
  refuseWhileRunning(bar);
  stop.down = true;
  const release = holdFirstStart(bar);
  await send(bar, ASKED);
  await press("Stop");
  await send(bar, WAITING);
  await press("Stop");
  await settle(release);
  expect(writes(bar, "PUT", STATE)).toHaveLength(4);
  stop.down = false;
  const held = Promise.withResolvers<void>();
  stop.hold = held.promise;
  const end = runView().querySelector<HTMLElement>("[data-plan-end]");
  if (end === null) throw new Error("the stopped card says nothing");
  await act(async () => within(end).getByRole("button", { name: "Continue" }).click());
  await flush();
  expect(writes(bar, "PUT", STATE)).toHaveLength(5);
  return () => held.resolve();
}

test("Stop while a Continue waits for the stop it owes sends no request, also after that stop answers", async () => {
  const bar = openBar();
  const stop = stopLine(bar);
  let release: () => void = () => undefined;
  try {
    release = await continueAfterFailedStops(bar, stop);
    await press("Stop");
    await settle(release);
    expect(started(bar)).toEqual([ASKED]);
  } finally {
    release();
    bar.restore();
  }
});

test("closing the bar while a Continue waits for the stop it owes sends no request, also after that stop answers", async () => {
  const bar = openBar();
  const stop = stopLine(bar);
  let release: () => void = () => undefined;
  try {
    release = await continueAfterFailedStops(bar, stop);
    bar.reopen();
    await flush();
    await settle(release);
    expect(started(bar)).toEqual([ASKED]);
  } finally {
    release();
    bar.restore();
  }
});

test("a stop that Dispatch answers with no such run owes nothing, and the card sends the next words as a new run", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.answers.set(`PUT ${STATE}`, () => {
      throw new ApiError(404, { code: "GOING_RUN_NOT_FOUND", error: "The run was not found." });
    });
    await press("Stop");
    expect(writes(bar, "PUT", STATE)).toHaveLength(1);
    await send(bar, WAITING);
    await tick(300, 50);
    expect(started(bar)).toEqual([ASKED, WAITING]);
    expect(writes(bar, "POST", "/api/v2/going-runs").at(-1)).not.toHaveProperty("continues");
  } finally {
    bar.restore();
  }
});

test("a follow-up that Dispatch refuses as not the latest is not sent again once the bar has closed", async () => {
  const bar = openBar();
  stopLine(bar);
  const starts = startsOf(bar);
  const held = Promise.withResolvers<void>();
  bar.answers.set(STARTS, async (body: unknown) => {
    if (Reflect.get(body as object, "continues") === undefined) return starts(body);
    await held.promise;
    throw new ApiError(409, { code: "GOING_RUN_NOT_LATEST", error: "A later run follows it." });
  });
  try {
    await planSeen(bar);
    await send(bar, WAITING);
    await tick(300, 50);
    expect(started(bar)).toEqual([ASKED, WAITING]);
    bar.reopen();
    await flush();
    await settle(() => held.resolve());
    expect(started(bar)).toEqual([ASKED, WAITING]);
  } finally {
    held.resolve();
    bar.restore();
  }
});

test("a request lost on another card is never named on this card", async () => {
  const bar = openBar();
  const starts = startsOf(bar);
  const other = "set DEMO-40 to P1";
  const later = "set DEMO-41 to P1 too";
  const lost = Promise.withResolvers<void>();
  bar.answers.set(STARTS, async (body: unknown) => {
    if (wordsOf(body) === other) {
      await lost.promise;
      throw new TypeError("Failed to fetch");
    }
    return starts(body);
  });
  try {
    await planSeen(bar);
    bar.reopen();
    await flush();
    await send(bar, other);
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    await bar.user.clear(box());
    await flush();
    await act(async () =>
      within(screen.getByTestId("kept-run")).getByRole("button", { name: "Open" }).click()
    );
    await flush();
    await settle(() => lost.resolve());
    await send(bar, later);
    await tick(300, 50);
    expect(started(bar)).toEqual([ASKED, other, later]);
    expect(runView().querySelector("[data-plan-carried]")).toBeNull();
    expect(runView().textContent).not.toContain(other);
  } finally {
    lost.resolve();
    bar.restore();
  }
});

const GONE = new ApiError(404, { code: "GOING_RUN_NOT_FOUND", error: "The run was not found." });

function carriedLine(): string | null {
  return runView().querySelector("[data-plan-carried]")?.textContent ?? null;
}

function heading(): string | undefined {
  return runView().querySelector("[data-plan-turn] h2")?.textContent ?? undefined;
}

test("Escape while a follow-up typed under a plan waits for that run's stop gives its words back to the box and sends nothing", async () => {
  const bar = openBar();
  const stop = stopLine(bar);
  const held = Promise.withResolvers<void>();
  try {
    await planSeen(bar);
    stop.hold = held.promise;
    await send(bar, WAITING);
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(bar.onClose).not.toHaveBeenCalled();
    await settle(() => held.resolve());
    expect(started(bar)).toEqual([ASKED]);
    expect(box().value).toBe(WAITING);
  } finally {
    held.resolve();
    bar.restore();
  }
});

test("Escape on a follow-up that Dispatch failed to start closes the bar, and the bar opens again with that follow-up's words, not the first request's", async () => {
  const bar = openBar();
  const starts = startsOf(bar);
  bar.answers.set(STARTS, (body: unknown) => {
    if (wordsOf(body) === WAITING) {
      throw new ApiError(500, { code: "INTERNAL", error: "Dispatch failed." });
    }
    return starts(body);
  });
  try {
    await planSeen(bar);
    await send(bar, WAITING);
    await tick(300, 50);
    expect(started(bar)).toEqual([ASKED, WAITING]);
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(bar.onClose).toHaveBeenCalled();
    bar.reopen();
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(box().value).toBe(WAITING);
  } finally {
    bar.restore();
  }
});

test("Escape on a request stopped before Dispatch named its run closes the bar, and the bar opens again with its words", async () => {
  const bar = openBar();
  const release = holdFirstStart(bar);
  try {
    await send(bar, ASKED);
    await press("Stop");
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(bar.onClose).toHaveBeenCalled();
    await settle(release);
    expect(writes(bar, "PUT", STATE)).toEqual([{ state: "stopped" }]);
    bar.reopen();
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(box().value).toBe(ASKED);
  } finally {
    release();
    bar.restore();
  }
});

test("Escape after a follow-up is sent and before Dispatch answers gives back that follow-up's words, and its run is stopped once it comes", async () => {
  const bar = openBar();
  const starts = startsOf(bar);
  const held = Promise.withResolvers<void>();
  bar.answers.set(STARTS, async (body: unknown) => {
    if (wordsOf(body) === WAITING) await held.promise;
    return starts(body);
  });
  try {
    await planSeen(bar);
    await send(bar, WAITING);
    expect(started(bar)).toEqual([ASKED, WAITING]);
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(bar.onClose).not.toHaveBeenCalled();
    expect(box().value).toBe(WAITING);
    await settle(() => held.resolve());
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-2/state")).toEqual([{ state: "stopped" }]);
  } finally {
    held.resolve();
    bar.restore();
  }
});

test("Escape after Dispatch answered a follow-up gives back the words the bar opened with", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await send(bar, WAITING);
    await tick(300, 50);
    expect(started(bar)).toEqual([ASKED, WAITING]);
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(box().value).toBe(ASKED);
  } finally {
    bar.restore();
  }
});

test("Escape while a Start over waits for a stop the card owes gives back the words the bar opened with, never every turn joined", async () => {
  const bar = openBar();
  const held = Promise.withResolvers<void>();
  try {
    await planSeen(bar);
    await send(bar, WAITING);
    await tick(300, 50);
    expect(started(bar)).toEqual([ASKED, WAITING]);
    owesStop("run-1", true);
    bar.answers.set("PUT /api/v2/going-runs/run-1/state", async () => {
      await held.promise;
      return runOf(bar, "run-1");
    });
    bar.runs.set("run-2", { ...runOf(bar, "run-2"), state: "waiting" });
    await give(bar, "run-2", "plan", { plan: 1, state: "waiting" });
    await press("Start over");
    await tick(300, 50);
    expect(started(bar)).toEqual([ASKED, WAITING]);
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(box().value).toBe(ASKED);
    await settle(() => held.resolve());
    expect(started(bar)).toEqual([ASKED, WAITING]);
  } finally {
    held.resolve();
    bar.restore();
  }
});

test("words under a plan whose run Dispatch deleted go as a new request: the heading names only them, and the request not carried is named", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    bar.answers.set(`PUT ${STATE}`, () => {
      throw GONE;
    });
    await send(bar, WAITING);
    await tick(300, 50);
    expect(started(bar)).toEqual([ASKED, WAITING]);
    expect(writes(bar, "POST", "/api/v2/going-runs").at(-1)).not.toHaveProperty("continues");
    expect(heading()).toBe(WAITING);
    expect(carriedLine()).toBe(`Not carried: “${ASKED}”. This request does not include it.`);
  } finally {
    bar.restore();
  }
});

test("words after a result whose run Dispatch deleted go as a new request instead of failing on the deleted run, and the line left for it is named, never its words", async () => {
  const bar = openBar();
  const starts = startsOf(bar);
  bar.answers.set(STARTS, (body: unknown) => {
    if (Reflect.get(body as object, "continues") === "run-1") throw GONE;
    return starts(body);
  });
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    await send(bar, WAITING);
    await tick(300, 50);
    expect(
      writes(bar, "POST", "/api/v2/going-runs").map((body) =>
        Reflect.get(body as object, "continues")
      )
    ).toEqual([undefined, "run-1", undefined]);
    expect(runView().textContent).not.toContain("The run was not found.");
    expect(heading()).toBe(WAITING);
    expect(runView().querySelector("[data-plan-gone]")?.textContent).toBe(CONVERSATION_GONE);
    expect(runView().textContent).not.toContain(ASKED);
    expect(carriedLine()).toBe("Not carried: the turn above. This request does not include it.");
  } finally {
    bar.restore();
  }
});

test("a run whose stop Dispatch answers with no such run is not offered again when the bar opens again", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.answers.set(`PUT ${STATE}`, () => {
      throw GONE;
    });
    await press("Stop");
    bar.reopen();
    await flush();
    expect(screen.queryByTestId("kept-run")).toBeNull();
  } finally {
    bar.restore();
  }
});
