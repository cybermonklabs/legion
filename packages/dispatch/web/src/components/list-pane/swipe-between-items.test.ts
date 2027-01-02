import { expect, test } from "bun:test";

import { layOutScrollBox } from "../../__tests__/scroll-box";
import { pansSideways, swipeBetweenItems, swipeStep } from "./swipe-between-items";

/** An opened item with something drawn in it, where a finger lands. */
function item(): { box: HTMLElement; words: HTMLElement } {
  const box = document.createElement("div");
  const words = document.createElement("p");
  box.append(words);
  document.body.append(box);
  return { box, words };
}

/** A finger's event as the browser sends it: happy-dom builds no `TouchEvent` with a touch list,
 *  and the rule reads the places of the touches alone, so the row dispatches an event carrying
 *  that one list. A move is cancelable, as the browser's own is, so a row can read whether the
 *  rule took it from the browser. Hands back the event it sent. */
function finger(
  on: HTMLElement,
  type: "touchstart" | "touchmove" | "touchend" | "touchcancel",
  ...points: readonly (readonly [across: number, down: number])[]
): Event {
  const event = new Event(type, { bubbles: true, cancelable: type === "touchmove" });
  Object.defineProperty(event, "touches", {
    value: points.map(([across, down]) => ({ clientX: across, clientY: down })),
  });
  on.dispatchEvent(event);
  return event;
}

/** The steps a swipe takes, and what it took: the view hands its two steps in at the lift. */
function steps() {
  const taken: string[] = [];
  return {
    taken,
    both: { next: () => taken.push("next"), previous: () => taken.push("previous") },
  };
}

test("a swipe steps to the item on the side it ran, and a short or a slanted one steps nowhere", () => {
  expect(swipeStep(-120, 10)).toBe("next");
  expect(swipeStep(120, -10)).toBe("previous");
  // Shorter than the travel a swipe must cover, however straight it is.
  expect(swipeStep(-40, 0)).toBeUndefined();
  expect(swipeStep(47, 0)).toBeUndefined();
  expect(swipeStep(48, 0)).toBe("previous");
  // The arc of a thumb scrolling the item down: far across, but much farther down.
  expect(swipeStep(-60, -320)).toBeUndefined();
  expect(swipeStep(-100, 60)).toBeUndefined();
  expect(swipeStep(-100, 49)).toBe("next");
  expect(swipeStep(0, 0)).toBeUndefined();
});

test("a swipe steps where the browser moves one touch object through the whole gesture", () => {
  const { box, words } = item();
  const { both, taken } = steps();
  const stop = swipeBetweenItems(box, () => both);
  const touch = { clientX: 320, clientY: 400 };
  const send = (type: string, touches: readonly (typeof touch)[]) => {
    const event = new Event(type, { bubbles: true, cancelable: type === "touchmove" });
    Object.defineProperty(event, "touches", { value: touches });
    words.dispatchEvent(event);
    return event;
  };
  try {
    send("touchstart", [touch]);
    touch.clientX = 200;
    expect(send("touchmove", [touch]).defaultPrevented, "the rule takes the move").toBe(true);
    send("touchend", []);
    expect(taken).toEqual(["next"]);
  } finally {
    stop();
    box.remove();
  }
});

test("a finger that runs across the item opens the item that side, and the lift reads the steps the view holds then", () => {
  const { box, words } = item();
  const { both, taken } = steps();
  const stop = swipeBetweenItems(box, () => both);
  try {
    finger(words, "touchstart", [320, 400]);
    finger(words, "touchmove", [240, 404]);
    finger(words, "touchend");
    expect(taken).toEqual(["next"]);

    finger(words, "touchstart", [60, 400]);
    finger(words, "touchmove", [200, 390]);
    finger(words, "touchend");
    expect(taken).toEqual(["next", "previous"]);
  } finally {
    stop();
    box.remove();
  }
});

test("a scroll down, a second finger and a cancelled touch step nowhere, and neither does a swipe after the view let go", () => {
  const { box, words } = item();
  const { both, taken } = steps();
  const stop = swipeBetweenItems(box, () => both);
  try {
    // A thumb's arc as it scrolls the item down: 60 px across over 320 px up the screen.
    finger(words, "touchstart", [200, 600]);
    finger(words, "touchmove", [170, 440]);
    finger(words, "touchmove", [140, 280]);
    finger(words, "touchend");
    expect(taken).toEqual([]);

    // A second finger joins: a pinch, not a swipe.
    finger(words, "touchstart", [320, 400]);
    finger(words, "touchmove", [280, 400], [120, 500]);
    finger(words, "touchmove", [240, 400]);
    finger(words, "touchend");
    expect(taken).toEqual([]);

    finger(words, "touchstart", [320, 400]);
    finger(words, "touchmove", [240, 400]);
    finger(words, "touchcancel");
    finger(words, "touchend");
    expect(taken).toEqual([]);

    stop();
    finger(words, "touchstart", [320, 400]);
    finger(words, "touchmove", [240, 400]);
    finger(words, "touchend");
    expect(taken).toEqual([]);
  } finally {
    stop();
    box.remove();
  }
});

test("a finger that lands in a block that pans sideways pans it and opens no item", () => {
  const { box } = item();
  const code = document.createElement("pre");
  box.append(code);
  layOutScrollBox(code, { client: 358, scroll: 1_200 });
  const { both, taken } = steps();
  const stop = swipeBetweenItems(box, () => both);
  try {
    expect(pansSideways(code, box)).toBe(true);
    finger(code, "touchstart", [320, 400]);
    finger(code, "touchmove", [240, 400]);
    finger(code, "touchend");
    expect(taken).toEqual([]);
  } finally {
    stop();
    box.remove();
  }
});

// The browser's own history gesture: a sideways move is taken from it as soon as the rule reads
// the gesture as this one's (`swipeTaken`), since neither `overscroll-behavior-x: none` nor
// `touch-action: pan-y pinch-zoom` kept Chromium off a swipe on an item that scrolls nowhere.
// A scroll down is left to
// the browser, which is what scrolls the item under the finger.
test("a sideways move is taken from the browser, and a move down is left to it", () => {
  const { box, words } = item();
  const { both } = steps();
  const stop = swipeBetweenItems(box, () => both);
  try {
    finger(words, "touchstart", [320, 400]);
    // Under the travel the rule reads: the browser still has it.
    expect(finger(words, "touchmove", [310, 400]).defaultPrevented).toBe(false);
    expect(finger(words, "touchmove", [280, 404]).defaultPrevented).toBe(true);
    finger(words, "touchend");

    finger(words, "touchstart", [200, 600]);
    expect(finger(words, "touchmove", [170, 440]).defaultPrevented).toBe(false);
    expect(finger(words, "touchmove", [140, 280]).defaultPrevented).toBe(false);
    finger(words, "touchend");
  } finally {
    stop();
    box.remove();
  }
});

test("a finger on an item that holds more across than its box shows steps all the same", () => {
  const { box, words } = item();
  // The item itself holds more across than its box shows, as an opened item with a wide block
  // in it does. A pan of the item is the swipe this reads, not a pan of a block in it.
  layOutScrollBox(box, { client: 358, scroll: 1_200 });
  const { both, taken } = steps();
  const stop = swipeBetweenItems(box, () => both);
  try {
    expect(pansSideways(words, box)).toBe(false);
    expect(pansSideways(box, box)).toBe(false);
    finger(words, "touchstart", [320, 400]);
    finger(words, "touchmove", [240, 404]);
    finger(words, "touchend");
    expect(taken).toEqual(["next"]);
  } finally {
    stop();
    box.remove();
  }
});

test("a finger in a scroller the browser pans no sideways steps, and in one it pans does not", () => {
  const { box } = item();
  // The pane's own scroller, which wears `touch-action: pan-y pinch-zoom` so that no sideways
  // pan of it reaches the browser (`.inbox-phone-item`): it holds more across than its box
  // shows and pans nowhere under a finger, so a swipe across it is the page's to read.
  const scroller = document.createElement("div");
  box.append(scroller);
  const words = scroller.appendChild(document.createElement("p"));
  layOutScrollBox(scroller, { client: 358, scroll: 1_200 });
  scroller.style.overflowX = "auto";
  const { both, taken } = steps();
  const stop = swipeBetweenItems(box, () => both);
  try {
    scroller.style.touchAction = "pan-y pinch-zoom";
    expect(pansSideways(words, box)).toBe(false);
    finger(words, "touchstart", [320, 400]);
    finger(words, "touchmove", [240, 404]);
    finger(words, "touchend");
    expect(taken).toEqual(["next"]);

    // The same scroller with the browser's own pan left on it is a block the finger pans.
    scroller.style.touchAction = "";
    expect(pansSideways(words, box)).toBe(true);
    finger(words, "touchstart", [320, 400]);
    finger(words, "touchmove", [240, 404]);
    finger(words, "touchend");
    expect(taken).toEqual(["next"]);
  } finally {
    stop();
    box.remove();
  }
});

test("a finger whose words the item removes under it opens the item that side all the same", () => {
  const { box, words } = item();
  const { both, taken } = steps();
  const stop = swipeBetweenItems(box, () => both);
  try {
    finger(words, "touchstart", [60, 400]);
    words.remove();
    expect(finger(words, "touchmove", [200, 390]).defaultPrevented).toBe(true);
    finger(words, "touchend");
    expect(taken).toEqual(["previous"]);

    finger(words, "touchmove", [340, 390]);
    finger(words, "touchend");
    expect(taken).toEqual(["previous"]);

    box.append(words);
    finger(words, "touchstart", [60, 400]);
    words.remove();
    finger(words, "touchmove", [200, 390]);
    finger(words, "touchcancel");
    finger(words, "touchend");
    expect(taken).toEqual(["previous"]);

    box.append(words);
    finger(words, "touchstart", [60, 400]);
    words.remove();
    finger(words, "touchmove", [200, 390]);
    stop();
    finger(words, "touchend");
    expect(taken).toEqual(["previous"]);
  } finally {
    stop();
    box.remove();
  }
});

test("a finger on the item's own box steps once for each swipe", () => {
  const { box } = item();
  const { both, taken } = steps();
  const stop = swipeBetweenItems(box, () => both);
  try {
    for (const _ of [1, 2]) {
      finger(box, "touchstart", [320, 400]);
      finger(box, "touchmove", [240, 404]);
      finger(box, "touchend");
    }
    expect(taken).toEqual(["next", "next"]);
  } finally {
    stop();
    box.remove();
  }
});

test("a block the item shows whole, and one that scrolls down alone, pan nowhere sideways", () => {
  const { box, words } = item();
  try {
    const code = document.createElement("pre");
    box.append(code);
    layOutScrollBox(code, { client: 358, scroll: 358 });
    expect(pansSideways(code, box)).toBe(false);
    expect(pansSideways(words, box)).toBe(false);
    expect(pansSideways(null, box)).toBe(false);
  } finally {
    box.remove();
  }
});

test("a scroller that is no code block, table or board pans sideways by its own overflow", () => {
  const { box } = item();
  const strip = document.createElement("div");
  box.append(strip);
  layOutScrollBox(strip, { client: 358, scroll: 900 });
  try {
    strip.style.overflowX = "hidden";
    expect(pansSideways(strip, box)).toBe(false);
    strip.style.overflowX = "auto";
    expect(pansSideways(strip, box)).toBe(true);
  } finally {
    box.remove();
  }
});
