import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { frameAndTasks } from "../../__tests__/frames";
import { api } from "../../api/client";
import { focusPaneLine, paneFit, usePane } from "./contents-frame";
import { PLACE_LINE } from "./IssueContents";
import { DETAILS_ATTRIBUTE } from "./margin-slot";

/**
 * The Contents pane's width and where it gives way (design part 3): 25 % of the window within 280
 * and 420 px, 280 px while Details is open, standing while the content column beside it keeps at
 * least 600 px of the window less the 56 px rail, the page's 28 px inset at each side, the 28 px
 * between the pane and the column, and Details' width.
 */

test("the pane is 25 % of the window within 280 and 420 px, and 280 px while Details is open", () => {
  expect([1024, 1440, 1680, 1920, 3840].map((width) => paneFit(width, 0).width)).toEqual([
    280, 360, 420, 420, 420,
  ]);
  expect([1440, 1920, 3840].map((width) => paneFit(width, 384).width)).toEqual([280, 280, 280]);
});

// With Details at its default 384 px the pane gives way below 1404 px, where the column would
// keep less than 600 px; a wider Details takes it away sooner.
test("the pane gives way while the column beside it would keep less than 600 px", () => {
  expect(paneFit(1024, 0).stands).toBe(true);
  expect(paneFit(1024, 384).stands).toBe(false);
  expect(paneFit(1403, 384).stands).toBe(false);
  expect(paneFit(1404, 384).stands).toBe(true);
  expect(paneFit(1440, 480).stands).toBe(false);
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

// The pane's fit is read for the whole page once (`readFrameWidths`), and measuring Details' box
// makes the browser lay the page out. A reader that mounts while others stand - the Outline
// control, drawn in the commit that draws the rows of a conversation - found the fit read and
// kept current, and measured the box again with every one of those rows just inserted: two
// layouts, about 220 ms at 390 px.
test("a reader of the pane's fit that mounts while another stands measures Details' box no more", () => {
  const box = document.createElement("aside");
  box.setAttribute(DETAILS_ATTRIBUTE, "");
  document.body.append(box);
  const measured = spyOn(box, "getBoundingClientRect");
  const login = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const first = renderHook(() => usePane(), { wrapper });
  try {
    const once = measured.mock.calls.length;
    expect(once, "the first reader measured nothing").toBeGreaterThan(0);
    const second = renderHook(() => usePane(), { wrapper });
    try {
      expect(
        measured.mock.calls.length,
        "a reader that mounted beside the first measured Details' box again"
      ).toBe(once);
    } finally {
      second.unmount();
    }
  } finally {
    first.unmount();
    measured.mockRestore();
    login.mockRestore();
  }
});
