import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: two Enter presses must land before the bar draws again, and user-event waits between keys.
import { act, fireEvent, screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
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
  wordsOf,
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

const WAITING = "set DEMO-16 to P2 as well";

function started(bar: Bar): string[] {
  return bar.sent
    .filter((one) => one.method === "POST" && one.path === "/api/v2/going-runs")
    .map((one) => wordsOf(one.body));
}

function holdFirst(bar: Bar): () => void {
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  const held = Promise.withResolvers<void>();
  let posts = 0;
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    posts += 1;
    if (posts === 1) await held.promise;
    return starts(body);
  });
  return () => held.resolve();
}

async function stoppedBeforeItStarted(bar: Bar): Promise<() => void> {
  const release = holdFirst(bar);
  await typeWords(bar, ASKED);
  await bar.user.keyboard("{Enter}");
  await flush();
  await bar.user.click(screen.getByRole("button", { name: "Stop" }));
  await flush();
  return release;
}

async function waitBehindTheStop(bar: Bar): Promise<void> {
  await typeWords(bar, WAITING);
  await bar.user.keyboard("{Enter}");
  await flush();
}

async function settle(release: () => void): Promise<void> {
  await act(async () => release());
  await flush();
  await tick(300, 50);
}

async function pressTwice(name: string, scope: HTMLElement = document.body): Promise<void> {
  const press = within(scope).getByRole("button", { name });
  await act(async () => {
    press.click();
    press.click();
    for (let turn = 0; turn < 50; turn += 1) await Promise.resolve();
  });
  await flush();
  await tick(300, 50);
}

test("Escape while a stopped request has not answered closes the card, and the words that wait for it are never sent", async () => {
  const bar = openBar();
  const release = await stoppedBeforeItStarted(bar);
  try {
    await waitBehindTheStop(bar);
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    await settle(release);
    expect(started(bar)).toEqual([ASKED]);
  } finally {
    release();
    bar.restore();
  }
});

test("closing the bar while a stopped request has not answered never sends the words that wait for it", async () => {
  const bar = openBar();
  const release = await stoppedBeforeItStarted(bar);
  try {
    await waitBehindTheStop(bar);
    bar.reopen();
    await flush();
    await settle(release);
    expect(started(bar)).toEqual([ASKED]);
  } finally {
    release();
    bar.restore();
  }
});

test("Continue pressed twice on a stopped request sends it once", async () => {
  const bar = openBar();
  const release = await stoppedBeforeItStarted(bar);
  try {
    const end = runView().querySelector<HTMLElement>("[data-plan-end]");
    if (end === null) throw new Error("the stopped card says nothing");
    await pressTwice("Continue", end);
    await settle(release);
    expect(started(bar)).toEqual([ASKED, ASKED]);
  } finally {
    release();
    bar.restore();
  }
});

test("Try again pressed twice after a refused start sends it once", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  let posts = 0;
  bar.answers.set("POST /api/v2/going-runs", (body: unknown) => {
    posts += 1;
    if (posts === 1) throw new ApiError(500, { code: "SERVER", error: "Dispatch could not start" });
    return starts(body);
  });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    await pressTwice("Try again");
    expect(started(bar)).toEqual([ASKED, ASKED]);
  } finally {
    bar.restore();
  }
});

test("Start over pressed twice starts one run", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "waiting" });
    await give(bar, "run-1", "plan", { plan: 1, state: "waiting" });
    await pressTwice("Start over");
    expect(started(bar)).toEqual([ASKED, ASKED]);
  } finally {
    bar.restore();
  }
});

test("words sent while Start over stops the run stay in the box and start no run", async () => {
  const bar = openBar();
  const held = Promise.withResolvers<void>();
  bar.answers.set("PUT /api/v2/going-runs/run-1/state", async () => {
    await held.promise;
    const stopped = { ...runOf(bar, "run-1"), state: "stopped" as const };
    bar.runs.set("run-1", stopped);
    return stopped;
  });
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "waiting" });
    await give(bar, "run-1", "plan", { plan: 1, state: "waiting" });
    await bar.user.click(screen.getByRole("button", { name: "Start over" }));
    await flush();
    await typeWords(bar, WAITING);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(started(bar)).toEqual([ASKED]);
    expect(box().value).toBe(WAITING);
    await settle(() => held.resolve());
    expect(started(bar)).toEqual([ASKED, ASKED]);
  } finally {
    held.resolve();
    bar.restore();
  }
});

test("Enter pressed twice with words on a stopped card sends them once", async () => {
  const bar = openBar();
  const release = await stoppedBeforeItStarted(bar);
  try {
    await typeWords(bar, WAITING);
    await act(async () => {
      fireEvent.keyDown(box(), { key: "Enter" });
      fireEvent.keyDown(box(), { key: "Enter" });
    });
    await flush();
    await settle(release);
    expect(started(bar)).toEqual([ASKED, WAITING]);
  } finally {
    release();
    bar.restore();
  }
});
