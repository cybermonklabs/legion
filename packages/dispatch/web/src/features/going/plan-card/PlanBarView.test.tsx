import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  type Bar,
  box,
  flush,
  focusOn,
  give,
  openBar,
  planSeen,
  pressRepeatedEnter,
  runsStarted,
  runView,
  showPlan,
  ticks,
  typeWords,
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

test("rows that were in view stay seen when the view moves back up, so Enter approves where the view is", async () => {
  const bar = openBar();
  const place = placeBelowAnEarlierResult();
  try {
    await planSeen(bar);
    expect(runView().scrollTop).toBe(900);
    runView().scrollTop = 0;
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(runView().scrollTop).toBe(0);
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

function placePlan(
  heights: readonly number[],
  viewOf: number | (() => number) = VIEW
): { restore: () => void } {
  const tops: number[] = [];
  let next = PLAN_TOP;
  for (const height of heights) {
    tops.push(next);
    next += height + ROW_GAP;
  }
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const view = typeof viewOf === "number" ? viewOf : viewOf();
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
  const line = hintLine();
  return line?.startsWith("Enter ") ? line : undefined;
}

test("on a plan of five rows with two in view, Enter brings the first row not yet in view to the top with a line kept, sends nothing, and approves only once every row was in view and 600 ms after the last scroll", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    expect(runView().scrollTop).toBe(0);
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(330);
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(630);
    expect(enterHint()).toBeUndefined();
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(630);
    await tick(600, 100);
    expect(enterHint()).toBe("Enter to approve");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("a row seen whole before the view shrank, and now cut by the foot, is brought in by Enter before any row under it", async () => {
  const bar = openBar();
  let view = 470;
  const place = placePlan([140, 140, 140, 140, 140], () => view);
  try {
    await planSeen(bar, rowsOf(5));
    expect(runView().scrollTop).toBe(0);
    view = 350;
    await act(async () => {
      window.dispatchEvent(new Event("resize"));
    });
    await flush();
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop, "the second row's top, a line under the view's top").toBe(180);
    await tick(600, 100);
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop, "the third row's top, a line under the view's top").toBe(330);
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

test("a row taller than the view whose middle was never in view stays unseen after a jump to its end, and Enter brings in the middle before it approves", async () => {
  const bar = openBar();
  const place = placePlan([100, 900]);
  try {
    await planSeen(bar, rowsOf(2));
    await scrollTo(720);
    await tick(700, 100);
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(320);
    await tick(700, 100);
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(640);
    await tick(700, 100);
    expect(enterHint()).toBe("Enter to approve");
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

function placeUnderItsRequest(): { restore: () => void } {
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scrolled = this.closest<HTMLElement>("[data-testid='plan-run']")?.scrollTop ?? 0;
    if (this.getAttribute("data-testid") === "plan-run") return rect(0, VIEW);
    if (this.hasAttribute("data-plan-turn")) return rect(-scrolled, 40);
    if (this.hasAttribute("data-plan-now")) return rect(500 - scrolled, 400);
    if (this.hasAttribute("data-plan-foot")) return rect(840 - scrolled, FOOT);
    const row = this.getAttribute("data-plan-row");
    if (row !== null) return rect(540 + Number(row) * 100 - scrolled, 90);
    return rect(0, 0);
  });
  return { restore: () => spy.mockRestore() };
}

test("Enter brings into view a plan that its own request and steps push below the view, and approves only once its rows are seen and 600 ms later", async () => {
  const bar = openBar();
  const place = placeUnderItsRequest();
  try {
    await planSeen(bar, rowsOf(3));
    expect(runView().scrollTop).toBe(0);
    expect(enterHint()).toBe("Enter to see the plan");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(500);
    expect(enterHint()).toBeUndefined();
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(500);
    await tick(600, 100);
    expect(enterHint()).toBe("Enter to approve");
    await enter(bar);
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
    expect(runView().scrollTop).toBe(330);
    runView().scrollTop = 450;
    await tick(600, 100);
    for (let press = 0; press < 4; press += 1) await pressRepeatedEnter(box());
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("Enter on a row's tick follows the same rule: it brings in rows until every row was in view", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    await focusOn(ticks()[0]);
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(330);
    await scrollTo(450);
    await tick(600, 100);
    await focusOn(ticks()[0]);
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("a row 2 px taller than the room above the foot still counts as seen whole, so Enter reaches the approval", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140], 198);
  try {
    await planSeen(bar, rowsOf(3));
    for (let press = 0; press < 6 && enterHint() !== "Enter to approve"; press += 1) {
      await focusOn(box());
      await enter(bar);
      await tick(600, 100);
    }
    expect(enterHint()).toBe("Enter to approve");
  } finally {
    place.restore();
    bar.restore();
  }
});

function approveControl(): HTMLElement {
  return screen.getByRole("button", { name: /^Approve \d+ change/u });
}

test("Enter on the focused Approve button follows the same rule as Enter in the box: it brings in a row not yet in view and approves nothing", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    await focusOn(approveControl());
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(330);
    await focusOn(approveControl());
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(630);
    await tick(600, 100);
    await focusOn(approveControl());
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("with words in the box, Enter on a tick or on the Approve button approves nothing, sends nothing, and puts the focus back in the box", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140], 700);
  try {
    await planSeen(bar, rowsOf(3));
    expect(enterHint()).toBe("Enter to approve");
    await bar.user.click(box());
    await bar.user.paste("also set DEMO-30 to P2");
    expect(enterHint()).toBe("Enter to send");
    const sent = runsStarted(bar).length;
    for (const target of [ticks()[0], approveControl()]) {
      await focusOn(target);
      await enter(bar);
      expect(writes(bar, "PUT", REVIEW)).toEqual([]);
      expect(runsStarted(bar)).toHaveLength(sent);
      expect(document.activeElement).toBe(box());
      expect(box().value).toBe("also set DEMO-30 to P2");
    }
  } finally {
    place.restore();
    bar.restore();
  }
});

function enterMark(): Element | null {
  return approveControl().querySelector("[data-enter-key]");
}

function titleBox(): HTMLElement {
  return within(runView()).getByRole("textbox", { name: "Title of the new issue in row 2" });
}

function hintLine(): string | undefined {
  return document.querySelector("[data-bar-hint]")?.textContent ?? undefined;
}

test("with Discard focused the hint says that Enter discards, not that it approves, and Approve shows no Enter mark", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140], 700);
  try {
    await planSeen(bar, rowsOf(3));
    expect(enterHint()).toBe("Enter to approve");
    expect(enterMark()).not.toBeNull();
    const reject = screen.getByRole("button", { name: "Discard" });
    await focusOn(reject);
    expect(enterHint()).toBe("Enter to discard");
    expect(enterMark()).toBeNull();
    await focusOn(box());
    expect(enterHint()).toBe("Enter to approve");
    expect(enterMark()).not.toBeNull();
    await focusOn(reject);
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([expect.objectContaining({ decision: "reject" })]);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("with words in the box, a focused tick, title box or Approve says that Enter goes back to the words, and Enter does only that", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140], 700);
  try {
    await planSeen(bar);
    await bar.user.click(box());
    await bar.user.paste("also set DEMO-30 to P2");
    expect(enterHint()).toBe("Enter to send");
    const sent = runsStarted(bar).length;
    for (const target of [ticks()[0], titleBox(), approveControl()]) {
      await focusOn(target);
      expect(enterHint()).toBe("Enter to go back to your words");
      expect(enterMark()).toBeNull();
      await enter(bar);
      expect(document.activeElement).toBe(box());
      expect(enterHint()).toBe("Enter to send");
      expect(runsStarted(bar)).toHaveLength(sent);
      expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    }
  } finally {
    place.restore();
    bar.restore();
  }
});

test("Approve shows the Enter mark only while Enter would approve", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    expect(enterMark()).toBeNull();
    await enter(bar);
    await enter(bar);
    await tick(600, 100);
    expect(enterHint()).toBe("Enter to approve");
    expect(enterMark()).not.toBeNull();
    await bar.user.type(box(), "also DEMO-30");
    expect(enterHint()).toBe("Enter to send");
    expect(enterMark()).toBeNull();
  } finally {
    place.restore();
    bar.restore();
  }
});

test("Enter in a title box finishes the edit and puts the focus in the box, and the next Enter approves", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140], 700);
  try {
    await planSeen(bar);
    await bar.user.clear(titleBox());
    await bar.user.type(titleBox(), "Parse every footnote");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(document.activeElement).toBe(box());
    expect(enterHint()).toBe("Enter to approve");
    await focusOn(titleBox());
    expect(hintLine()).toBe("Enter to finish the title");
    expect(enterMark()).toBeNull();
    await focusOn(box());
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
    expect(JSON.stringify(writes(bar, "PUT", REVIEW))).toContain("Parse every footnote");
  } finally {
    place.restore();
    bar.restore();
  }
});

async function scrollTo(top: number): Promise<void> {
  await act(async () => {
    runView().scrollTop = top;
    runView().dispatchEvent(new Event("scroll"));
  });
  await flush();
}

test("after ArrowUp to the last row and a jump to the end, Enter brings in the first row not yet in view and approves nothing", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    await focusOn(box());
    await bar.user.keyboard("{ArrowUp}");
    expect(document.activeElement).toBe(ticks().at(-1) ?? null);
    await scrollTo(450);
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(330);
    await tick(600, 100);
    expect(enterHint()).toBe("Enter to approve");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

for (const [way, steps] of [
  ["a jump to the end", [150]],
  ["the wheel", [60, 120, 150]],
] as const) {
  test(`a scroll by ${way} that brings in a change not yet in view starts the 600 ms wait again: Enter at once approves nothing, Enter 700 ms later approves`, async () => {
    const bar = openBar();
    const place = placePlan([140, 140, 140]);
    try {
      await planSeen(bar, rowsOf(3));
      await tick(700, 100);
      expect(enterHint()).toBe("Enter to see the rest of the plan");
      for (const top of steps) await scrollTo(top);
      expect(enterHint()).toBeUndefined();
      await enter(bar);
      expect(writes(bar, "PUT", REVIEW)).toEqual([]);
      expect(runView().scrollTop).toBe(150);
      await tick(700, 100);
      expect(enterHint()).toBe("Enter to approve");
      await enter(bar);
      expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
    } finally {
      place.restore();
      bar.restore();
    }
  });
}

test("once every change was in view, a scroll back up starts no wait, and Enter at once approves", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(3));
    await scrollTo(150);
    await tick(700, 100);
    expect(enterHint()).toBe("Enter to approve");
    await scrollTo(0);
    expect(enterHint()).toBe("Enter to approve");
    await enter(bar);
    expect(runView().scrollTop).toBe(0);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

const EARLY = "New changes came into view. Press Approve again.";

function earlyWords(): HTMLElement | null {
  const foot = approveControl().closest<HTMLElement>("[data-plan-foot]");
  return foot === null ? null : within(foot).queryByText(EARLY);
}

const presses = [
  [
    "Approve",
    async (bar: Bar) => {
      await bar.user.click(approveControl());
      await flush();
    },
  ],
  [
    "Enter",
    async (bar: Bar) => {
      await focusOn(box());
      await enter(bar);
    },
  ],
] as const;

for (const [name, press] of presses) {
  test(`a press of ${name} in the 600 ms after a scroll brought in a change not yet in view sends nothing and says so beside Approve, and the next press after the wait approves once`, async () => {
    const bar = openBar();
    const place = placePlan([140, 140, 140]);
    try {
      await planSeen(bar, rowsOf(3));
      await tick(700, 100);
      await scrollTo(150);
      expect(approveControl().getAttribute("aria-disabled")).toBe("true");
      expect(hintLine() ?? "").not.toContain("to approve");
      expect(earlyWords()).toBeNull();
      await press(bar);
      expect(writes(bar, "PUT", REVIEW)).toEqual([]);
      const words = earlyWords();
      expect(words).not.toBeNull();
      expect(approveControl().getAttribute("aria-describedby")?.split(" ")).toContain(
        words?.id ?? "no words"
      );
      await tick(700, 100);
      expect(earlyWords()).not.toBeNull();
      expect(hintLine()).toBe("Enter to approve");
      await press(bar);
      expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
      expect(earlyWords()).toBeNull();
    } finally {
      place.restore();
      bar.restore();
    }
  });
}

test("the words beside Approve after a press in the wait go a few seconds later, and nothing is sent", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(3));
    await tick(700, 100);
    await scrollTo(150);
    await bar.user.click(approveControl());
    await flush();
    expect(earlyWords()).not.toBeNull();
    await tick(5_000, 500);
    expect(earlyWords()).toBeNull();
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("a small scroll that brings no change into view for the first time starts no wait: Approve is not refused and approves at once", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    await tick(700, 100);
    await scrollTo(20);
    expect(approveControl().getAttribute("aria-disabled")).toBeNull();
    await bar.user.click(approveControl());
    await flush();
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
    expect(earlyWords()).toBeNull();
  } finally {
    place.restore();
    bar.restore();
  }
});

test("once every change was in view, a small scroll down starts no wait, and Enter at once approves", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(3));
    await scrollTo(150);
    await tick(700, 100);
    await scrollTo(160);
    expect(enterHint()).toBe("Enter to approve");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("rows that come into view through a new drawing, with no scroll, start the 600 ms wait again, so Enter at once approves nothing", async () => {
  const bar = openBar();
  let view = VIEW;
  const place = placePlan([140, 140, 140, 140], () => view);
  try {
    await planSeen(bar, rowsOf(4));
    await tick(700, 100);
    view = 760;
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    await bar.user.click(box());
    await bar.user.paste("x");
    await bar.user.clear(box());
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    await tick(700, 100);
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("rows that the Enter itself finds in view for the first time start the 600 ms wait, so that Enter approves nothing", async () => {
  const bar = openBar();
  let view = VIEW;
  const place = placePlan([140, 140, 140, 140], () => view);
  try {
    await planSeen(bar, rowsOf(4));
    await tick(700, 100);
    view = 760;
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    await tick(700, 100);
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("a row that Dispatch changes counts as not yet in view again, and the person's own ticks change nothing of that", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    await enter(bar);
    await enter(bar);
    await tick(600, 100);
    expect(enterHint()).toBe("Enter to approve");
    const last = ticks().at(-1);
    if (last === undefined) throw new Error("the plan has no tick");
    await bar.user.click(last);
    await flush();
    expect(enterHint()).toBe("Enter to approve");
    const rows = rowsOf(5).rows ?? [];
    await showPlan(
      bar,
      changePlan(
        rows.map((row) => (row.row === 4 ? { ...row, after: { priority: 2 } } : row)),
        { version: "v2" }
      )
    );
    await tick(700, 100);
    expect(runView().scrollTop).toBe(0);
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    await focusOn(box());
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(630);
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
      await focusOn(box());
      await enter(bar, keys);
    }
    await focusOn(ticks()[0]);
    await enter(bar, "{Shift>}{Enter}{/Shift}");
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(0);
    await focusOn(box());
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

test("with no row ticked the hint says that no change is ticked instead of naming Enter, and Enter approves nothing", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140], 700);
  try {
    await planSeen(bar, rowsOf(3));
    expect(enterHint()).toBe("Enter to approve");
    for (const one of ticks()) await bar.user.click(one);
    await flush();
    expect(ticks().filter((one) => (one as HTMLInputElement).checked)).toEqual([]);
    expect(enterHint()).toBeUndefined();
    expect(
      [...document.querySelectorAll("p, span")].some(
        (line) => line.textContent === "No change is ticked."
      )
    ).toBe(true);
    await focusOn(box());
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    const first = ticks()[0];
    if (first === undefined) throw new Error("the plan has no tick");
    await bar.user.click(first);
    await flush();
    expect(enterHint()).toBe("Enter to approve");
  } finally {
    place.restore();
    bar.restore();
  }
});

test("a row that fits in the view counts as seen only once it was whole in view, so a row whose title never showed stays unseen", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    await scrollTo(100);
    await scrollTo(360);
    await tick(700, 100);
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(runView().scrollTop).toBe(330);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("on a plan of 14 rows each Enter brings in a whole view of rows not yet seen, so four presses bring in every row", async () => {
  const bar = openBar();
  const place = placePlan(Array.from({ length: 14 }, () => 100));
  try {
    await planSeen(bar, rowsOf(14));
    let presses = 0;
    while (enterHint() !== "Enter to approve" && presses < 14) {
      presses += 1;
      await enter(bar);
      expect(writes(bar, "PUT", REVIEW)).toEqual([]);
      await tick(700, 100);
    }
    expect(presses).toBe(4);
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("where a row and the line kept above it do not both fit, Enter drops the line and still brings in each row", async () => {
  const bar = openBar();
  const place = placePlan([61, 61, 61], 131);
  try {
    await planSeen(bar, rowsOf(3));
    expect(enterHint()).toBe("Enter to see the plan");
    for (const top of [40, 111, 182]) {
      await enter(bar);
      expect(runView().scrollTop).toBe(top);
      await tick(700, 100);
    }
    expect(enterHint()).toBe("Enter to approve");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    place.restore();
    bar.restore();
  }
});

test("the plan of a follow-up's new run starts with no row seen, though its rows are the same as the plan before", async () => {
  const bar = openBar();
  const place = placePlan([140, 140, 140, 140, 140]);
  try {
    await planSeen(bar, rowsOf(5));
    await enter(bar);
    await enter(bar);
    await tick(700, 100);
    expect(enterHint()).toBe("Enter to approve");
    await typeWords(bar, "and DEMO-30 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    await showPlan(bar, { ...rowsOf(5), run: "run-2" }, "run-2");
    await tick(700, 100);
    expect(runView().scrollTop).toBe(0);
    expect(enterHint()).toBe("Enter to see the rest of the plan");
    await enter(bar);
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-2/plan-review")).toEqual([]);
  } finally {
    place.restore();
    bar.restore();
  }
});

function approveButton(): HTMLElement | null {
  return screen.queryByRole("button", { name: "Approve 3 changes" });
}

async function tryToApprove(bar: ReturnType<typeof openBar>): Promise<void> {
  await focusOn(box());
  await enter(bar);
  const button = approveButton();
  if (button !== null) {
    await act(async () => button.click());
    await flush();
  }
}

test("Enter and Approve never approve a plan that Dispatch no longer has, and the hint offers no approval", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    expect(enterHint()).toBe("Enter to approve");
    bar.readFault.current = new ApiError(404, { code: "RUN_NOT_FOUND", error: "no such run" });
    await give(bar, "run-1", "row", { plan: 1, row: 0 });
    expect(runView().textContent).toContain("Dispatch can no longer show this.");
    expect(enterHint()).toBeUndefined();
    await tryToApprove(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
  } finally {
    bar.restore();
  }
});

test("when the plan's read fails Enter reads it again instead of approving, and approves once the read comes back", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    bar.readFault.current = new TypeError("Failed to fetch");
    await give(bar, "run-1", "row", { plan: 1, row: 0 });
    await tick(2000, 200);
    expect(enterHint()).toBe("Enter to read the plan again");
    const reads = bar.reads.length;
    await tryToApprove(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    expect(bar.reads.length).toBeGreaterThan(reads);
    bar.readFault.current = undefined;
    await focusOn(box());
    await enter(bar);
    await tick(700, 100);
    expect(enterHint()).toBe("Enter to approve");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    bar.restore();
  }
});

test("while a read of the plan is still out, Enter and Approve approve nothing and the hint says that Dispatch reads the plan again", async () => {
  const bar = openBar();
  const slow = Promise.withResolvers<void>();
  try {
    await planSeen(bar);
    bar.readHold.current = slow.promise;
    await give(bar, "run-1", "row", { plan: 1, row: 0 });
    expect(hintLine()).toBe("Dispatch is reading the plan again.");
    expect(runView().textContent).toContain("Dispatch is reading the plan again.");
    expect(runView().textContent).not.toContain("Read the plan first.");
    await tryToApprove(bar);
    expect(writes(bar, "PUT", REVIEW)).toEqual([]);
    bar.readHold.current = undefined;
    await act(async () => slow.resolve());
    await flush();
    expect(enterHint()).toBe("Enter to approve");
    await focusOn(box());
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
  } finally {
    slow.resolve();
    bar.restore();
  }
});

test("once Enter approves, the hint stops offering an approval while Dispatch answers", async () => {
  const bar = openBar();
  const answer = Promise.withResolvers<void>();
  bar.answers.set(`PUT ${REVIEW}`, () =>
    answer.promise.then(() => changePlan(rowsOf(3).rows ?? [], { state: "approved" }))
  );
  try {
    await planSeen(bar);
    expect(enterHint()).toBe("Enter to approve");
    await enter(bar);
    expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
    expect(enterHint()).toBeUndefined();
  } finally {
    answer.resolve();
    bar.restore();
  }
});

function placeBelowSteps(
  heights: readonly number[],
  view: number,
  start: number
): { restore: () => void } {
  const tops: number[] = [];
  let next = start + 40;
  for (const height of heights) {
    tops.push(next);
    next += height;
  }
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scrolled = this.closest<HTMLElement>("[data-testid='plan-run']")?.scrollTop ?? 0;
    if (this.getAttribute("data-testid") === "plan-run") return rect(0, view);
    if (this.hasAttribute("data-plan-turn")) return rect(-scrolled, 40);
    if (this.hasAttribute("data-plan-now")) return rect(start - scrolled, next - start);
    if (this.hasAttribute("data-plan-foot"))
      return rect(Math.min(view - FOOT, next - scrolled), FOOT);
    const row = this.getAttribute("data-plan-row");
    if (row !== null) return rect((tops[Number(row)] ?? 0) - scrolled, heights[Number(row)] ?? 0);
    return rect(0, 0);
  });
  return { restore: () => spy.mockRestore() };
}

for (const [size, view, count, height, start] of [
  ["320x568", 420, 6, 85, 500],
  ["1300x900", 700, 26, 61, 300],
] as const) {
  test(`at ${size} Enter on a plan of ${count} changes under their steps brings in every row a view at a time before it approves`, async () => {
    const bar = openBar();
    const place = placeBelowSteps(
      Array.from({ length: count }, () => height),
      view,
      start
    );
    try {
      await planSeen(bar, rowsOf(count));
      expect(enterHint()).toBe(
        start < view - FOOT ? "Enter to see the rest of the plan" : "Enter to see the plan"
      );
      let presses = 0;
      while (enterHint() !== "Enter to approve" && presses < count) {
        presses += 1;
        const before = runView().scrollTop;
        await enter(bar);
        expect(runView().scrollTop).not.toBe(before);
        expect(writes(bar, "PUT", REVIEW)).toEqual([]);
        await tick(700, 100);
      }
      const views = Math.ceil((start + 40 + count * height) / (view - FOOT));
      expect(presses).toBeLessThanOrEqual(views + 1);
      await enter(bar);
      expect(writes(bar, "PUT", REVIEW)).toHaveLength(1);
    } finally {
      place.restore();
      bar.restore();
    }
  });
}
