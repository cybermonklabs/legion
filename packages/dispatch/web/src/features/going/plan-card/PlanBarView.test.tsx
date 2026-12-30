import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  box,
  flush,
  openBar,
  planSeen,
  pressRepeatedEnter,
  runView,
  ticks,
  writes,
} from "./plan-bar-fixture";
import { changePlan, planRow } from "./plan-fixture";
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

test("Enter in the box approves only a plan whose rows are in view, brings it into view first, and waits 600 ms after that", async () => {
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
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    await tick(600, 100);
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

const VIEW = 400;
const FOOT = 60;
const ROW_GAP = 10;
const PLAN_TOP = 50;

function placePlan(heights: readonly number[], view = VIEW): { restore: () => void } {
  const tops: number[] = [];
  let next = PLAN_TOP;
  for (const height of heights) {
    tops.push(next);
    next += height + ROW_GAP;
  }
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scrolled = this.closest<HTMLElement>("[data-testid='plan-run']")?.scrollTop ?? 0;
    if (this.getAttribute("data-testid") === "plan-run") return rect(0, view);
    if (this.hasAttribute("data-plan-turn")) return rect(-scrolled, 40);
    if (this.hasAttribute("data-plan-foot"))
      return rect(Math.min(view - FOOT, next - scrolled), FOOT);
    const row = this.getAttribute("data-plan-row");
    if (row !== null) return rect((tops[Number(row)] ?? 0) - scrolled, heights[Number(row)] ?? 0);
    return rect(0, 0);
  });
  return { restore: () => spy.mockRestore() };
}

function rowsOf(count: number) {
  return changePlan(
    Array.from({ length: count }, (_, at) =>
      planRow(at, { issue: `DEMO-${20 + at}`, item: `DEMO-${20 + at}` })
    )
  );
}

async function enter(bar: ReturnType<typeof openBar>, keys = "{Enter}"): Promise<void> {
  await bar.user.keyboard(keys);
  await flush();
}

function enterHint(): string | undefined {
  return [...document.querySelectorAll("p")]
    .map((line) => line.textContent ?? "")
    .find((text) => text.startsWith("Enter "));
}

test("on a plan of five rows with two in view, Enter scrolls on by a view less a line, sends nothing, and approves only at the end and 600 ms after the last scroll", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    expect(runView().scrollTop).toBe(0);
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(VIEW - FOOT - 20);
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(450);
    expect(enterHint()).toBe("Enter to approve");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(450);
    await tick(600, 100);
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("a row taller than the view is scrolled to its end before Enter approves", async () => {
  const bar = openBar();
  const place = placePlan([900]);
  try {
    await planSeen(bar, rowsOf(1));
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(VIEW - FOOT - 20);
    await tick(600, 100);
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(610);
    await tick(600, 100);
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("a plan that fits in the view is approved by the first Enter, as before", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140], 700);
  try {
    await planSeen(bar, rowsOf(3));
    expect(enterHint()).toBe("Enter to approve");
    await enter(bar);
    expect(runView().scrollTop).toBe(0);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("a held Enter scrolls once and never approves, also when its repeats reach the end", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    await enter(bar);
    for (let press = 0; press < 4; press += 1) await pressRepeatedEnter(box());
    expect(runView().scrollTop).toBe(VIEW - FOOT - 20);
    runView().scrollTop = 450;
    await tick(600, 100);
    for (let press = 0; press < 4; press += 1) await pressRepeatedEnter(box());
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("Enter on a row's tick follows the same rule: it scrolls on while the end of the plan is out of view", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    ticks()[0]?.focus();
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(VIEW - FOOT - 20);
    runView().scrollTop = 450;
    await tick(600, 100);
    ticks()[0]?.focus();
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("Enter with Ctrl, Cmd or Alt in the empty box, or with Shift on a tick, neither approves nor scrolls", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140], 700);
  try {
    await planSeen(bar, rowsOf(3));
    for (const keys of [
      "{Control>}{Enter}{/Control}",
      "{Meta>}{Enter}{/Meta}",
      "{Alt>}{Enter}{/Alt}",
    ]) {
      box().focus();
      await enter(bar, keys);
    }
    ticks()[0]?.focus();
    await enter(bar, "{Shift>}{Enter}{/Shift}");
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(0);
    box().focus();
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("the hint under the box says Enter sends once the box has words, on a plan whose end is out of view", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    await bar.user.type(box(), "also DEMO-30");
    expect(enterHint()).toBe("Enter to send");
  } finally {
    place.restore();
    bar.restore();
  }
});
