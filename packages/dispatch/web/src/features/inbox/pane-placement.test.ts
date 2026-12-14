import { afterEach, beforeEach, expect, jest, test } from "bun:test";

import { nextFrame } from "../../__tests__/frames";
import { moveTheBox } from "../doc/readers-place";
import { holdSection } from "./pane-placement";

// The hold's two clocks are timers of the test's own process, so every row runs them on Bun's
// fake clock and moves it to the millisecond a clock should end the hold, and to the one
// before: no row waits real time, and no load can make a slow machine read as a settled drawing.
beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(() => {
  jest.useRealTimers();
});

const QUIET_MS = 150;
const BOUNDS = { limitMs: 2_000, quietMs: QUIET_MS };

/** A column with something drawn in it, which is where a reader's press lands. */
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
    // The document drawing itself is not the reader moving: the placement is applied again for
    // every block that lands above the heading, which is the defect this hold exists for.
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
    // No drawing pass has started the clocks, so neither can end the hold: none is armed, and
    // the pane writes the column only from the pass that tells the hold, and its own cleanup
    // releases it.
    expect(jest.getTimerCount()).toBe(0);
    jest.advanceTimersByTime(QUIET_MS * 10);
    expect(hold.writes()).toBe(true);
  } finally {
    hold.release();
    box.remove();
  }
});

test("a hold is let go once the drawing has been quiet", () => {
  const { box } = column();
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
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

test("a drawing pass inside the quiet keeps the hold", () => {
  const { box } = column();
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
    jest.advanceTimersByTime(QUIET_MS - 1);
    hold.drawing();
    // The second pass started the quiet again: the hold outlives the moment the first pass's
    // quiet would have ended, and ends a whole quiet after the second.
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
  // A quiet longer than this row takes: the limit is the only clock that can end this hold, and
  // it counts from the first pass, whatever passes come after it.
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

// Selecting another row is a press in the list beside the column, and the column it opens is
// placed at its section like any other.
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

// happy-dom scrolls nothing and reports no scroll, so each row writes the offset and reports the
// scroll as a browser would.
function scrolledTo(box: HTMLElement, top: number): void {
  box.scrollTop = top;
  box.dispatchEvent(new Event("scroll"));
}

// A find-in-page jump, a link to a block, an assistive tool or a script's `scrollIntoView`: none
// is a press, wheel, touch or key in the column, and the next drawing pass would undo it.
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

// The browser anchors or clamps the column's scroll in the layout after what it holds changed,
// and reports that scroll a frame later: that is the page re-laid, not somebody taking the column.
test("a scroll as what the column holds changes leaves it held, and one two quiet frames later lets it go", async () => {
  const { box, inside } = column();
  const hold = holdSection(box, BOUNDS);
  try {
    hold.drawing();
    inside.append("A block drawn above the reader.");
    await Promise.resolve();
    scrolledTo(box, 140);
    expect(hold.writes()).toBe(true);
    await nextFrame();
    await nextFrame();
    scrolledTo(box, 160);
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
