import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { flush, openBar, planSeen, runView, writes } from "./plan-bar-fixture";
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

const REVIEW = "/api/v2/going-runs/run-1/plan-review";

function rect(top: number, height: number): DOMRect {
  return {
    bottom: top + height,
    height,
    left: 0,
    right: 400,
    toJSON: () => ({}),
    top,
    width: 400,
    x: 0,
    y: top,
  };
}

function placeBelowAnEarlierResult(): { restore: () => void } {
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const view = this.closest<HTMLElement>("[data-testid='plan-run']");
    const scrolled = view?.scrollTop ?? 0;
    if (this.getAttribute("data-testid") === "plan-run") return rect(0, 700);
    if (this.hasAttribute("data-plan-turn")) return rect(900 - scrolled, 40);
    if (this.hasAttribute("data-plan-foot")) return rect(1400 - scrolled, 60);
    const row = this.getAttribute("data-plan-row");
    if (row !== null) return rect(1000 + Number(row) * 120 - scrolled, 110);
    return rect(0, 0);
  });
  return { restore: () => spy.mockRestore() };
}

test("a new plan below an earlier result is scrolled to its request, with its rows in view", async () => {
  const bar = openBar();
  const place = placeBelowAnEarlierResult();
  try {
    await planSeen(bar);
    expect(runView().scrollTop).toBe(900);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("Enter in the box approves only a plan whose rows are in view, and brings it into view first", async () => {
  const bar = openBar();
  const place = placeBelowAnEarlierResult();
  try {
    await planSeen(bar);
    runView().scrollTop = 0;
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(900);
    await tick(100, 10);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("Enter does not approve while the plan's foot covers every row", async () => {
  const bar = openBar();
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.getAttribute("data-testid") === "plan-run") return rect(0, 700);
    if (this.hasAttribute("data-plan-foot")) return rect(600, 100);
    const row = this.getAttribute("data-plan-row");
    if (row !== null) return rect(560 + Number(row) * 120, 110);
    return rect(0, 0);
  });
  try {
    await planSeen(bar);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
  } finally {
    spy.mockRestore();
    bar.restore();
  }
});
