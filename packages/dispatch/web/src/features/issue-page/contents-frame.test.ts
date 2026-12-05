import { afterEach, expect, test } from "bun:test";

import { renderHook } from "@testing-library/react";
import { frameAndTasks } from "../../__tests__/frames";
import { CONTENTS_PANE_QUERY, focusPaneLine, usePaneWidth } from "./contents-frame";
import { frameAt } from "./frame-width-fixture";
import { PLACE_LINE } from "./IssueContents";
import { useFrameQuery } from "./page-frame";

test("the pane is 240 or 260 px wide by the width of its frame", () => {
  const frame = frameAt(1024);
  const { result } = renderHook(usePaneWidth, frame);
  const widths = (frames: readonly number[]) =>
    frames.map((width) => {
      frame.resize(width);
      return result.current;
    });
  expect(widths([1024, 1440, 1680, 1920, 3840])).toEqual([240, 260, 260, 260, 260]);
  expect(widths([1440, 1920, 3840].map((width) => width - 384))).toEqual([240, 260, 260]);
});

test("the pane gives way where Details leaves a frame under 64 rem", () => {
  const frame = frameAt(1024);
  const { result } = renderHook(() => useFrameQuery(CONTENTS_PANE_QUERY), frame);
  expect(result.current).toBe(true);
  frame.resize(1024 - 384);
  expect(result.current).toBe(false);
  frame.resize(1407 - 384);
  expect(result.current).toBe(false);
  frame.resize(1408 - 384);
  expect(result.current).toBe(true);
  frame.resize(1440 - 480);
  expect(result.current).toBe(false);
});

/** The pane as `IssueContentsPane` draws it, built by hand: one Contents entry for each of `ids`,
 *  the one of `marked` carrying the current mark, the line of the reader's place. */
function paneOf(ids: readonly string[], marked: string): HTMLElement {
  const pane = document.createElement("aside");
  pane.setAttribute("data-testid", "issue-contents");
  for (const id of ids) {
    const entry = document.createElement("div");
    entry.setAttribute("data-contents-entry", id);
    entry.setAttribute("role", "treeitem");
    entry.tabIndex = -1;
    pane.append(entry);
  }
  document.body.append(pane);
  markPlace(pane, marked);
  return pane;
}

/** Moves the current mark to the entry of `id`, as the reader's place moving does. */
function markPlace(pane: HTMLElement, id: string): void {
  for (const entry of pane.querySelectorAll("[data-contents-entry]")) {
    entry.setAttribute("aria-selected", String(entry.getAttribute("data-contents-entry") === id));
  }
}

/** The id of the entry that holds the focus, if one does. */
function focusedEntry(): string | null | undefined {
  return document.activeElement?.getAttribute("data-contents-entry");
}

afterEach(() => {
  // A reader's act ends any hold a row left, before its pane goes.
  window.dispatchEvent(new Event("pointerdown"));
  document.body.replaceChildren();
});

// The pane opened by the reader takes the focus on its line of the reader's place (design part
// 3.3), and the place moves once the rows the pane narrowed are laid out again: the focus goes
// with the mark until the reader acts, and stays where the reader's act left it after that.
test("the pane the reader opens takes the focus on the place's line and keeps it there as the place moves", async () => {
  const pane = paneOf(["first", "second", "third"], "second");
  focusPaneLine();
  await frameAndTasks();
  expect(focusedEntry(), "the opened pane did not focus its line of the place").toBe("second");
  markPlace(pane, "third");
  await frameAndTasks();
  expect(focusedEntry(), "the focus stayed on the line the mark left").toBe("third");
  expect(pane.querySelector(PLACE_LINE)).toBe(document.activeElement);
  window.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp" }));
  markPlace(pane, "first");
  await frameAndTasks();
  expect(focusedEntry(), "the focus followed the mark after the reader's key").toBe("third");
});

// A focus the page gives elsewhere - a control of the view, say - is no line of the pane's to
// take back.
test("the pane leaves a focus it did not give where it is as the place moves", async () => {
  const pane = paneOf(["first", "second"], "first");
  const control = document.createElement("button");
  document.body.append(control);
  focusPaneLine();
  await frameAndTasks();
  expect(focusedEntry()).toBe("first");
  control.focus();
  markPlace(pane, "second");
  await frameAndTasks();
  expect(document.activeElement, "the pane took back a focus it did not give").toBe(control);
});
