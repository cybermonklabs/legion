import { afterEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { userPreferenceStorageKey } from "../shell/userPreference";
import { PaneDivider } from "./PaneDivider";
import { clampListWidth, DEFAULT_LIST_WIDTH, LIST_MIN_WIDTH, useListWidth } from "./useInboxLayout";

afterEach(() => {
  cleanup();
  window.localStorage.clear();
});

const STORAGE_KEY = userPreferenceStorageKey("alice", "inbox.list-width");

/** The divider as the Inbox mounts it: the width it carries is the stored preference, and what
 *  it writes goes back to that preference. happy-dom lays nothing out, so the grid has no width
 *  and the line holds the list to its minimum alone. */
function Columns(): ReactNode {
  const [width, setWidth] = useListWidth();
  return (
    <div>
      <PaneDivider onWidthChange={setWidth} width={width} />
      <span data-testid="width">{width}</span>
    </div>
  );
}

function renderDivider(): void {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  render(
    <QueryClientProvider client={client}>
      <Columns />
    </QueryClientProvider>
  );
}

/** Where the divider says it stands: the list's width in pixels. */
function standsAt(): number {
  return Number(screen.getByTestId("inbox-pane-divider").getAttribute("aria-valuenow"));
}

test("the list starts at its default width, and nothing is kept until the reader moves the line", () => {
  renderDivider();
  expect(screen.getByTestId("width").textContent).toBe(String(DEFAULT_LIST_WIDTH));
  expect(standsAt()).toBe(DEFAULT_LIST_WIDTH);
  expect(window.localStorage.getItem(STORAGE_KEY)).toBeNull();
});

test("the arrow keys move the line 24 px, left narrowing the list, and keep the width in the browser", async () => {
  const user = userEvent.setup();
  renderDivider();
  const divider = screen.getByTestId("inbox-pane-divider");
  const initialWidth = standsAt();
  // The keys are the line's own, so the reader is on it: a press on it would start a drag.
  divider.focus();
  await user.keyboard("{ArrowLeft}");
  expect(standsAt()).toBe(initialWidth - 24);
  await user.keyboard("{ArrowRight}");
  expect(standsAt()).toBe(initialWidth);
  await user.keyboard("{ArrowRight}");
  expect(standsAt()).toBe(initialWidth + 24);
  expect(window.localStorage.getItem(STORAGE_KEY)).toBe(String(initialWidth + 24));
  // A key that is not an arrow leaves the line where it stands.
  await user.keyboard("{Enter}");
  expect(standsAt()).toBe(initialWidth + 24);
});

test("a double-click puts the line back where it started", async () => {
  const user = userEvent.setup();
  renderDivider();
  const divider = screen.getByTestId("inbox-pane-divider");
  const initialWidth = standsAt();
  divider.focus();
  await user.keyboard("{ArrowLeft}{ArrowLeft}");
  expect(standsAt()).toBe(initialWidth - 2 * 24);
  await user.dblClick(divider);
  expect(standsAt()).toBe(DEFAULT_LIST_WIDTH);
  expect(window.localStorage.getItem(STORAGE_KEY)).toBe(String(DEFAULT_LIST_WIDTH));
});

test("the width the reader set is read back on the next load, never below the list's minimum", () => {
  window.localStorage.setItem(STORAGE_KEY, "600");
  renderDivider();
  expect(standsAt()).toBe(600);
  cleanup();

  // A value from another build, or one a person edited, never opens a list that cannot be read:
  // it is held to the minimum, and nonsense falls back to the default.
  window.localStorage.setItem(STORAGE_KEY, "120");
  renderDivider();
  expect(standsAt()).toBe(LIST_MIN_WIDTH);
  cleanup();

  window.localStorage.setItem(STORAGE_KEY, "not a width");
  renderDivider();
  expect(standsAt()).toBe(DEFAULT_LIST_WIDTH);
});

test("a list width is held between the list's minimum and the widest that leaves the pane its own", () => {
  expect(clampListWidth(100, 700)).toBe(LIST_MIN_WIDTH);
  expect(clampListWidth(900, 700)).toBe(700);
  expect(clampListWidth(500.4, 700)).toBe(500);
  // A grid too narrow for both minimums still keeps the list's.
  expect(clampListWidth(500, 200)).toBe(LIST_MIN_WIDTH);
  expect(clampListWidth(Number.NaN, 700)).toBe(DEFAULT_LIST_WIDTH);
});
