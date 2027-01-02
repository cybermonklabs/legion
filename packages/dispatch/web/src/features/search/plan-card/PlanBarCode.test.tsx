import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { act, screen } from "@testing-library/react";

import { realClock } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  ASKED,
  astrolabe,
  box,
  DO_ROW,
  flush,
  openBar,
  planSeen,
  runsStarted,
  typeWords,
} from "./plan-bar-fixture";
import { resetKeptRun } from "./run-store";
import * as loader from "./run-view-loader";
import { loadRunView, resetRunView } from "./run-view-store";

interface HeldCode {
  readonly promise: Promise<loader.RunViewParts>;
  readonly resolve: (parts: loader.RunViewParts) => void;
}

let parts: loader.RunViewParts;
let code: HeldCode;
let load: Mock<typeof loader.importRunView>;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(async () => {
  parts = await loader.importRunView();
  resetRunView();
  code = Promise.withResolvers<loader.RunViewParts>();
  load = spyOn(loader, "importRunView").mockImplementation(() => code.promise);
  jest.useFakeTimers();
});

afterEach(async () => {
  realClock();
  load.mockRestore();
  resetRunView();
  await loadRunView();
  resetKeptRun();
});

async function codeComes(): Promise<void> {
  await act(async () => {
    code.resolve(parts);
    await code.promise;
  });
  await flush();
}

function frame(): string {
  return screen.getByRole("dialog", { name: "Search" }).innerHTML;
}

test("the bar asks for the plan card's code as it opens, before any run", async () => {
  const bar = openBar();
  try {
    await flush();
    expect(load).toHaveBeenCalledTimes(1);
    expect(runsStarted(bar)).toEqual([]);
  } finally {
    bar.restore();
  }
});

test("Enter on Do before the plan card's code has come keeps the bar's frame as it was, and the run shows as the code comes", async () => {
  const bar = openBar({ hits: [astrolabe] });
  try {
    await typeWords(bar, ASKED);
    await flush();
    expect(box().getAttribute("aria-activedescendant")).toBe(DO_ROW);
    const before = frame();
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(frame()).toBe(before);
    expect(runsStarted(bar)).toEqual([]);
    await codeComes();
    expect(screen.getByTestId("plan-run")).toBeDefined();
    expect(runsStarted(bar)).toEqual(["do"]);
    expect(box().value).toBe("");
  } finally {
    bar.restore();
  }
});

test("a second Enter while the code is on its way starts one run", async () => {
  const bar = openBar();
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await bar.user.keyboard("{Enter}");
    await codeComes();
    expect(runsStarted(bar)).toEqual(["do"]);
  } finally {
    bar.restore();
  }
});

test("a kept run opens with its plan once the code has come", async () => {
  await codeComes();
  const bar = openBar();
  try {
    await planSeen(bar);
    bar.reopen();
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Open" }));
    await flush();
    expect(screen.getByTestId("plan-run").textContent).toContain(ASKED);
  } finally {
    bar.restore();
  }
});
