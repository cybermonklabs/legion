import { afterEach, beforeEach, expect, jest, test } from "bun:test";

import { nextFrame } from "../../__tests__/frames";
import { moveTheBox } from "../doc/readers-place";
import { holdSection, thePlacementLeftItThere } from "./pane-placement";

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

// A hold ended before the thread opens would leave it unopened, however soon its read lands after.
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

// The browser lays the column out again in the frame after what it holds changed, so a scroll
// reported then is no sign that the browser made it: one the page did not record and that leaves
// the column short of its end is somebody else's, and the next drawing pass would undo it.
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

/** Lays `box` out as a column `size.height` tall over content `size.tall` high, which happy-dom
 *  does not; the row changes `size` as the column or its content changes. */
function laidOut(box: HTMLElement, size: { height: number; tall: number }): void {
  Object.defineProperty(box, "clientHeight", { configurable: true, get: () => size.height });
  Object.defineProperty(box, "scrollHeight", { configurable: true, get: () => size.tall });
}

// A column whose content got shorter than where it stood, or which itself got taller, is put at
// its new end by the browser: that is the page laid out again, not somebody taking the column.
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

// A browser reports one scroll for every move of a frame: the page's write and the clamp after it
// in that frame come as one scroll, from where the column stood before the write.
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

// The column is one element, which outlives the item: the reader's own scroll of one item leaves
// it wherever they took it, and the next item's shorter content clamps it from there.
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

// The browser's own scroll anchoring moves the column, with no record, whenever something grows
// above what it anchors to; while the hold is on, every drawing pass puts the column back itself.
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

// A wheel or a key the engine animates, or a finger's fling, goes on scrolling the column for
// frames after the act, and the reader may open the next item meanwhile, whose hold is armed on
// the same column after the act it would have let go at.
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

// The phone view's strip reads it: a scroll the page writes while a placement holds the column
// opens its item, no move of the reader's, and a browser can report that scroll only after the
// placement has let the column go.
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
