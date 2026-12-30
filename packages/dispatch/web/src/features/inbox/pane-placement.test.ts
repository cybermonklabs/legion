import { afterEach, beforeEach, expect, jest, test } from "bun:test";

import { holdSection, takeSectionPlacement } from "./pane-placement";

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

test("a released hold stays let go, whatever the reader does next", () => {
  const { box, inside } = column();
  const hold = holdSection(box);
  hold.release();

  expect(hold.writes()).toBe(false);
  inside.dispatchEvent(new Event("pointerdown", { bubbles: true }));
  expect(hold.writes()).toBe(false);
  box.remove();
});

test("while a placement holds the column its scrolls are the placement's, and the reader's touch gives them back", () => {
  const { box, inside } = column();
  const first = holdSection(box, BOUNDS);
  const second = holdSection(box, BOUNDS);
  try {
    box.scrollTop = 240;
    expect(takeSectionPlacement(box)).toBe(true);
    first.release();
    expect(takeSectionPlacement(box)).toBe(true);
    inside.dispatchEvent(new Event("touchstart", { bubbles: true }));
    expect(takeSectionPlacement(box)).toBe(false);
  } finally {
    first.release();
    second.release();
  }
});
