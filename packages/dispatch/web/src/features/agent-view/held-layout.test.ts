import { afterEach, expect, spyOn, test } from "bun:test";
import { waitFor } from "@testing-library/react";

import { nextFrame } from "../../__tests__/frames";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { heldLayouts } from "./held-layout";
import { HELD_LAYOUT_ATTRIBUTE } from "./readers-line";

afterEach(() => {
  document.body.replaceChildren();
});

/** A held box named `id` whose top stands `top` px under the top of the screen, 50 px tall. */
function box(id: string, top: number): HTMLElement {
  const element = document.createElement("div");
  element.id = id;
  element.getBoundingClientRect = () => new DOMRect(0, top, 400, 50);
  document.body.append(element);
  return element;
}

/** Each layout mark set (`+`) or taken away (`-`) on a box, by the box's id, in order: a box starts
 *  with none, and each change of the attribute sets or takes it away in turn, as happy-dom reports
 *  no old value for an attribute that held the empty string. */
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

test("a thread in front lays each held box out from the frame after it is drawn, the nearest the screen first, and lets the browser skip it again a frame later", async () => {
  const layouts = heldLayouts();
  const watched = watchMarks();
  try {
    layouts.add(box("far", window.innerHeight + 4_000));
    layouts.add(box("above", -3_050));
    layouts.add(box("on", 100));
    layouts.inFront(true);

    // The frame that draws a page of earlier turns lays none of them out.
    await nextFrame();
    expect(watched.marks()).toEqual([]);

    await nextFrame();
    expect(watched.marks()).toEqual(["on+", "above+", "far+"]);

    await nextFrame();
    expect(watched.marks()).toEqual(["on+", "above+", "far+", "on-", "above-", "far-"]);

    await nextFrame();
    expect(watched.marks()).toHaveLength(6);
  } finally {
    layouts.inFront(false);
    watched.stop();
  }
});

test("no held box is laid out while the reader's own scroll may still be moving the page, and each is laid out once it ends", async () => {
  // The follow hook's own watch, which the live view always holds.
  const stopWatching = watchTheReadersScroll(() => {});
  const layouts = heldLayouts();
  const watched = watchMarks();
  try {
    window.dispatchEvent(new Event("wheel"));
    expect(theReaderIsScrolling()).toBe(true);
    layouts.add(box("held", 2_000));
    layouts.inFront(true);
    // Two frames with no scroll end the reader's scroll.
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

test("a thread whose own layout takes as long after one box as after many lays more boxes out each frame, not fewer", async () => {
  const layouts = heldLayouts();
  const watched = watchMarks();
  // The page's clock, which only a layout of the thread moves.
  let clock = 0;
  const now = spyOn(performance, "now").mockImplementation(() => clock);
  try {
    for (let index = 0; index < 100; index += 1) {
      const held = box(`held-${index}`, 2_000 + index * 50);
      const rect = held.getBoundingClientRect;
      // A read after the layout ahead marked boxes lays the whole thread out, in 30 ms.
      held.getBoundingClientRect = () => {
        if (held.hasAttribute(HELD_LAYOUT_ATTRIBUTE)) clock += 30;
        return rect();
      };
      layouts.add(held);
    }
    layouts.inFront(true);
    // The frame that draws the boxes, then 4, 8, 16, 32 and 64 boxes a frame.
    for (let frame = 0; frame < 6; frame += 1) await nextFrame();
    expect(watched.marks().filter((mark) => mark.endsWith("+"))).toHaveLength(100);
  } finally {
    now.mockRestore();
    layouts.inFront(false);
    watched.stop();
  }
});
