import { afterEach, expect, spyOn, test } from "bun:test";
import { waitFor } from "@testing-library/react";

import { nextFrame } from "../../__tests__/frames";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { type HeldLayouts, heldLayouts } from "./held-layout";
import { HELD_LAYOUT_ATTRIBUTE } from "./readers-line";

afterEach(() => {
  document.body.replaceChildren();
});

function box(id: string, top: number): HTMLElement {
  const element = document.createElement("div");
  element.id = id;
  element.getBoundingClientRect = () => new DOMRect(0, top, 400, 50);
  document.body.append(element);
  return element;
}

/** Each change of the attribute sets or takes the mark away in turn: happy-dom reports no old
 *  value for an attribute that held the empty string. */
function watchMarks(): { marks: () => string[]; stop: () => void } {
  const marks: string[] = [];
  const marked = new Set<string>();
  const record = (records: MutationRecord[]) => {
    for (const { target } of records) {
      if (!(target instanceof Element)) continue;
      const set = !marked.delete(target.id);
      if (set) marked.add(target.id);
      marks.push(`${target.id}${set ? "+" : "-"}`);
    }
  };
  const watch = new MutationObserver(record);
  watch.observe(document.body, { attributeFilter: [HELD_LAYOUT_ATTRIBUTE], subtree: true });
  return {
    marks: () => {
      record(watch.takeRecords());
      return marks;
    },
    stop: () => watch.disconnect(),
  };
}

test("a thread in front lays each held box out from the frame after it is drawn, one box in the first frame and twice as many in the next, the nearest the screen first, and lets the browser skip it again a frame later", async () => {
  const layouts = heldLayouts();
  const watched = watchMarks();
  try {
    layouts.add(box("far", window.innerHeight + 4_000));
    layouts.add(box("above", -3_050));
    layouts.add(box("on", 100));
    layouts.inFront(true);

    await nextFrame();
    expect(watched.marks()).toEqual([]);

    await nextFrame();
    expect(watched.marks()).toEqual(["on+"]);

    await nextFrame();
    expect(watched.marks()).toEqual(["on+", "on-", "above+", "far+"]);

    await nextFrame();
    expect(watched.marks()).toEqual(["on+", "on-", "above+", "far+", "above-", "far-"]);

    await nextFrame();
    expect(watched.marks()).toHaveLength(6);
  } finally {
    layouts.inFront(false);
    watched.stop();
  }
});

test("no held box is laid out while the reader's own scroll may still be moving the page, and each is laid out once it ends", async () => {
  const stopWatching = watchTheReadersScroll(() => {});
  const layouts = heldLayouts();
  const watched = watchMarks();
  try {
    window.dispatchEvent(new Event("wheel"));
    expect(theReaderIsScrolling()).toBe(true);
    layouts.add(box("held", 2_000));
    layouts.inFront(true);
    while (theReaderIsScrolling()) {
      expect(watched.marks()).toEqual([]);
      await nextFrame();
    }
    await waitFor(() => expect(watched.marks()).toEqual(["held+", "held-"]));
  } finally {
    layouts.inFront(false);
    watched.stop();
    stopWatching();
  }
});

test("a held box the reader's scroll brings onto the thread's screen is laid out in that scroll, before its frame draws, and left to the browser once the scroll ends", async () => {
  const stopWatching = watchTheReadersScroll(() => {});
  const layouts = heldLayouts();
  const watched = watchMarks();
  const thread = box("thread", 0);
  thread.getBoundingClientRect = () => new DOMRect(0, 0, 400, 300);
  const landed = box("landed", 100);
  const hit = spyOn(document, "elementFromPoint").mockImplementation((_x, y) =>
    y >= 100 && y < 150 ? landed : thread
  );
  try {
    layouts.add(landed);
    layouts.add(box("far", 4_000));
    layouts.inFront(true);
    window.dispatchEvent(new Event("wheel"));
    layouts.scrolled(thread);
    expect(watched.marks()).toEqual(["landed+"]);

    await nextFrame();
    expect(watched.marks()).toEqual(["landed+"]);
    while (theReaderIsScrolling()) await nextFrame();
    await waitFor(() => expect(watched.marks().slice(0, 2)).toEqual(["landed+", "landed-"]));
  } finally {
    hit.mockRestore();
    layouts.inFront(false);
    watched.stop();
    stopWatching();
  }
});

test("a thread behind the one in front lays no held box out until it comes in front, and a box taken away before its frame is never laid out", async () => {
  const layouts = heldLayouts();
  const watched = watchMarks();
  try {
    layouts.add(box("kept", 2_000));
    const takeAway = layouts.add(box("gone", 1_000));
    for (const _ of [0, 1, 2]) await nextFrame();
    expect(watched.marks()).toEqual([]);

    takeAway();
    layouts.inFront(true);
    await waitFor(() => expect(watched.marks()).toEqual(["kept+", "kept-"]));
  } finally {
    layouts.inFront(false);
    watched.stop();
  }
});

test("a held box whose estimate changes after it was laid out is laid out again, as one whose words changed", async () => {
  const layouts = heldLayouts();
  const watched = watchMarks();
  try {
    const held = box("held", 2_000);
    held.style.containIntrinsicBlockSize = "auto 40px";
    layouts.add(held);
    layouts.inFront(true);
    await waitFor(() => expect(watched.marks()).toEqual(["held+", "held-"]));

    held.style.containIntrinsicBlockSize = "auto 60px";
    await waitFor(() => expect(watched.marks()).toEqual(["held+", "held-", "held+", "held-"]));
  } finally {
    layouts.inFront(false);
    watched.stop();
  }
});

/** A page's clock, which only a layout of the thread moves: by `layoutMs`, and by `boxMs` for each
 *  box it lays out. */
interface LayoutClock {
  boxMs: number;
  layoutMs: number;
  now: number;
}

function timedBoxes(layouts: HeldLayouts, clock: LayoutClock, from: number, count: number): void {
  for (let index = from; index < from + count; index += 1) {
    const held = box(`held-${index}`, 2_000 + index * 50);
    const rect = held.getBoundingClientRect;
    held.getBoundingClientRect = () => {
      if (held.hasAttribute(HELD_LAYOUT_ATTRIBUTE)) {
        const boxes = document.querySelectorAll(`[${HELD_LAYOUT_ATTRIBUTE}]`).length;
        clock.now += clock.layoutMs + clock.boxMs * boxes;
      }
      return rect();
    };
    layouts.add(held);
  }
}

test("a thread whose own layout takes as long after one box as after many lays more boxes out each frame, not fewer", async () => {
  const layouts = heldLayouts();
  const watched = watchMarks();
  const clock: LayoutClock = { boxMs: 0, layoutMs: 30, now: 0 };
  const now = spyOn(performance, "now").mockImplementation(() => clock.now);
  try {
    timedBoxes(layouts, clock, 0, 100);
    layouts.inFront(true);
    for (let frame = 0; frame < 8; frame += 1) await nextFrame();
    expect(watched.marks().filter((mark) => mark.endsWith("+"))).toHaveLength(100);
  } finally {
    now.mockRestore();
    layouts.inFront(false);
    watched.stop();
  }
});

test("a thread whose own layout costs more once a page of earlier turns joins it lays the page's boxes out, from one box in the first frame, as many a frame as before, not fewer", async () => {
  const layouts = heldLayouts();
  const watched = watchMarks();
  const clock: LayoutClock = { boxMs: 0, layoutMs: 30, now: 0 };
  const now = spyOn(performance, "now").mockImplementation(() => clock.now);
  try {
    timedBoxes(layouts, clock, 0, 100);
    layouts.inFront(true);
    for (let frame = 0; frame < 8; frame += 1) await nextFrame();
    expect(watched.marks().filter((mark) => mark.endsWith("+"))).toHaveLength(100);

    clock.layoutMs = 60;
    timedBoxes(layouts, clock, 100, 400);
    for (let frame = 0; frame < 13; frame += 1) await nextFrame();
    expect(watched.marks().filter((mark) => mark.endsWith("+"))).toHaveLength(500);
  } finally {
    now.mockRestore();
    layouts.inFront(false);
    watched.stop();
  }
});

test("a thread whose boxes each add to its frame's layout lays out no more boxes a frame after it is laid out anew twice, as a width change or a page of earlier turns does, than before: as many as take under its frame target", async () => {
  const layouts = heldLayouts();
  const watched = watchMarks();
  const clock: LayoutClock = { boxMs: 1.5, layoutMs: 30, now: 0 };
  const now = spyOn(performance, "now").mockImplementation(() => clock.now);
  const laid = () => watched.marks().filter((mark) => mark.endsWith("+")).length;
  const mostInAFrame: number[] = [];
  try {
    layouts.inFront(true);
    for (const batch of [0, 1, 2]) {
      timedBoxes(layouts, clock, batch * 60, 60);
      let most = 0;
      for (let frame = 0; frame < 14; frame += 1) {
        const before = laid();
        await nextFrame();
        most = Math.max(most, laid() - before);
      }
      mostInAFrame.push(most);
    }
    expect(laid()).toBe(180);
    expect(mostInAFrame).toEqual([8, 8, 8]);
  } finally {
    now.mockRestore();
    layouts.inFront(false);
    watched.stop();
  }
});
