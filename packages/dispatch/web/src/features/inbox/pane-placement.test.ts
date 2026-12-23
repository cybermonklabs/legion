import { afterEach, beforeEach, expect, jest, test } from "bun:test";

import { nextFrame } from "../../__tests__/frames";
import { moveTheBox } from "../doc/readers-place";
import { holdSection, thePlacementLeftItThere } from "./pane-placement";

beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(() => {
  jest.useRealTimers();
});

const QUIET_MS = 150;
const BOUNDS = { limitMs: 2_000, quietMs: QUIET_MS };

function column(): { box: HTMLElement; inside: HTMLElement } {
  const box = document.createElement("div");
  const inside = document.createElement("p");
  box.append(inside);
  document.body.append(box);
  return { box, inside };
}

test("a column nobody has touched is written while it draws, and is let go at the bound", () => {
  const { box } = column();
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
    expect(hold.writes()).toBe(true);
    jest.advanceTimersByTime(QUIET_MS - 1);
    expect(hold.writes()).toBe(true);
    jest.advanceTimersByTime(1);
    expect(hold.writes()).toBe(false);
  } finally {
    hold.release();
    box.remove();
  }
});

test("a hold nothing has drawn in writes on, however long it waits", () => {
  const { box } = column();
  const hold = holdSection(box, { limitMs: QUIET_MS, quietMs: QUIET_MS });
  try {
    expect(jest.getTimerCount()).toBe(0);
    jest.advanceTimersByTime(QUIET_MS * 10);
    expect(hold.writes()).toBe(true);
  } finally {
    hold.release();
    box.remove();
  }
});

test("a thread still to open is held past both clocks, and let go a quiet after it opens", () => {
  const { box } = column();
  let opening = true;
  const hold = holdSection(box, { ...BOUNDS, opening: () => opening });
  try {
    hold.drawing();
    jest.advanceTimersByTime(BOUNDS.limitMs + QUIET_MS);
    expect(hold.writes()).toBe(true);
    opening = false;
    jest.advanceTimersByTime(QUIET_MS);
    expect(hold.writes()).toBe(false);
  } finally {
    hold.release();
    box.remove();
  }
});

test("a drawing pass inside the quiet keeps the hold", () => {
  const { box } = column();
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
    jest.advanceTimersByTime(QUIET_MS - 1);
    hold.drawing();
    jest.advanceTimersByTime(QUIET_MS - 1);
    expect(hold.writes()).toBe(true);
    jest.advanceTimersByTime(1);
    expect(hold.writes()).toBe(false);
  } finally {
    hold.release();
    box.remove();
  }
});

test("a document that keeps drawing is let go at the limit", () => {
  const { box } = column();
  const hold = holdSection(box, { limitMs: 100, quietMs: 2_000 });
  try {
    hold.drawing();
    jest.advanceTimersByTime(50);
    hold.drawing();
    jest.advanceTimersByTime(49);
    expect(hold.writes()).toBe(true);
    jest.advanceTimersByTime(1);
    expect(hold.writes()).toBe(false);
  } finally {
    hold.release();
    box.remove();
  }
});

test("a reader action inside the quiet lets the column go at once", () => {
  const { box, inside } = column();
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
    jest.advanceTimersByTime(QUIET_MS - 1);
    inside.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    expect(hold.writes()).toBe(false);
  } finally {
    hold.release();
    box.remove();
  }
});

for (const action of ["pointerdown", "wheel", "touchstart", "keydown"]) {
  test(`${action} in the column is the reader moving on, so the column is let go`, () => {
    const { box, inside } = column();
    const hold = holdSection(box);
    try {
      inside.dispatchEvent(new Event(action, { bubbles: true }));
      expect(hold.writes()).toBe(false);
    } finally {
      hold.release();
      box.remove();
    }
  });
}

test("a press outside the column leaves it held", () => {
  const { box } = column();
  const elsewhere = document.createElement("button");
  document.body.append(elsewhere);
  const hold = holdSection(box);
  try {
    elsewhere.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    expect(hold.writes()).toBe(true);
  } finally {
    hold.release();
    box.remove();
    elsewhere.remove();
  }
});

test("an event of another kind leaves the column written until the bound", () => {
  const { box, inside } = column();
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
    inside.dispatchEvent(new Event("scroll", { bubbles: true }));
    inside.dispatchEvent(new Event("pointermove", { bubbles: true }));
    expect(hold.writes()).toBe(true);
    jest.advanceTimersByTime(QUIET_MS - 1);
    expect(hold.writes()).toBe(true);
    jest.advanceTimersByTime(1);
    expect(hold.writes()).toBe(false);
  } finally {
    hold.release();
    box.remove();
  }
});

function scrolledTo(box: HTMLElement, top: number): void {
  box.scrollTop = top;
  box.dispatchEvent(new Event("scroll"));
}

test("a scroll of the column nothing on the page wrote lets it go", () => {
  const { box } = column();
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
    scrolledTo(box, 120);
    expect(hold.writes()).toBe(false);
  } finally {
    hold.release();
    box.remove();
  }
});

test("a scroll the page's own place-keeping wrote leaves the column held", () => {
  const { box } = column();
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
    moveTheBox(box, 120);
    box.dispatchEvent(new Event("scroll"));
    expect(hold.writes()).toBe(true);
  } finally {
    hold.release();
    box.remove();
  }
});

test("a scroll nothing on the page wrote lets the column go in the frame after what it holds changed", async () => {
  const { box, inside } = column();
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
    inside.append("A block drawn above the reader.");
    await Promise.resolve();
    scrolledTo(box, 140);
    expect(hold.writes()).toBe(false);
  } finally {
    hold.release();
    box.remove();
  }
});

function laidOut(box: HTMLElement, size: { height: number; tall: number }): void {
  Object.defineProperty(box, "clientHeight", { configurable: true, get: () => size.height });
  Object.defineProperty(box, "scrollHeight", { configurable: true, get: () => size.tall });
}

test("the browser's clamp of the column to its new end leaves it held", () => {
  const { box } = column();
  const size = { height: 300, tall: 3_000 };
  laidOut(box, size);
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
    moveTheBox(box, 1_200);
    box.dispatchEvent(new Event("scroll"));
    size.tall = 1_000;
    scrolledTo(box, 700);
    expect(hold.writes()).toBe(true);
  } finally {
    hold.release();
    box.remove();
  }
});

test("a clamp in the frame the page wrote the column leaves it held", () => {
  const { box } = column();
  const size = { height: 300, tall: 3_000 };
  laidOut(box, size);
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
    moveTheBox(box, 1_200);
    size.tall = 1_000;
    scrolledTo(box, 700);
    expect(hold.writes()).toBe(true);
  } finally {
    hold.release();
    box.remove();
  }
});

test("the clamp of a column the reader took further down than the next item's content reaches leaves that item held", async () => {
  const { box, inside } = column();
  const size = { height: 300, tall: 3_000 };
  laidOut(box, size);
  const first = holdSection(box, BOUNDS);
  inside.dispatchEvent(new Event("wheel", { bubbles: true }));
  scrolledTo(box, 2_000);
  for (const _ of [0, 1, 2]) await nextFrame();
  const next = holdSection(box, BOUNDS);
  try {
    size.tall = 1_000;
    scrolledTo(box, 700);
    expect(next.writes()).toBe(true);
  } finally {
    first.release();
    next.release();
    box.remove();
  }
});

test("a scroll that brings the column down to its end lets it go", () => {
  const { box } = column();
  laidOut(box, { height: 300, tall: 1_000 });
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
    scrolledTo(box, 700);
    expect(hold.writes()).toBe(false);
  } finally {
    hold.release();
    box.remove();
  }
});

test("a held column's own scroll anchoring is off until the hold lets go, which gives back what the column had", () => {
  const { box } = column();
  box.style.setProperty("overflow-anchor", "auto");
  const hold = holdSection(box, BOUNDS);
  try {
    expect(box.style.getPropertyValue("overflow-anchor")).toBe("none");
    hold.release();
    expect(box.style.getPropertyValue("overflow-anchor")).toBe("auto");
  } finally {
    hold.release();
    box.remove();
  }
});

test("the tail of the reader's own scroll of the column leaves the next item's hold held, and a scroll once it has stopped lets it go", async () => {
  const { box, inside } = column();
  const first = holdSection(box, BOUNDS);
  first.drawing();
  jest.advanceTimersByTime(QUIET_MS);
  inside.dispatchEvent(new Event("wheel", { bubbles: true }));
  scrolledTo(box, 100);
  const next = holdSection(box, BOUNDS);
  try {
    scrolledTo(box, 160);
    await nextFrame();
    scrolledTo(box, 200);
    expect(next.writes()).toBe(true);
    for (const _ of [0, 1, 2]) await nextFrame();
    scrolledTo(box, 400);
    expect(next.writes()).toBe(false);
  } finally {
    first.release();
    next.release();
    box.remove();
  }
});

test("a released hold stays let go, whatever the reader does next", () => {
  const { box, inside } = column();
  const hold = holdSection(box);
  hold.release();

  expect(hold.writes()).toBe(false);
  inside.dispatchEvent(new Event("pointerdown", { bubbles: true }));
  expect(hold.writes()).toBe(false);
  box.remove();
});

test("the column stands where its placement left it from the page's write while held, and after the placement lets go until it stands anywhere else", () => {
  const { box } = column();
  try {
    moveTheBox(box, 100);
    expect(thePlacementLeftItThere(box)).toBe(false);

    const hold = holdSection(box);
    moveTheBox(box, 100);
    expect(thePlacementLeftItThere(box)).toBe(true);
    moveTheBox(box, 100);
    hold.release();
    expect(thePlacementLeftItThere(box)).toBe(true);

    moveTheBox(box, 100);
    expect(thePlacementLeftItThere(box)).toBe(false);
    moveTheBox(box, -100);
    expect(thePlacementLeftItThere(box)).toBe(false);
  } finally {
    box.remove();
  }
});

test("a scroll of a held column nothing on the page wrote is no placement's", () => {
  const { box } = column();
  const hold = holdSection(box);
  try {
    moveTheBox(box, 100);
    box.scrollTop = 220;
    expect(thePlacementLeftItThere(box)).toBe(false);
  } finally {
    hold.release();
    box.remove();
  }
});
