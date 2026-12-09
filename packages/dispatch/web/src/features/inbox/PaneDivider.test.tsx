import { afterEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { userPreferenceStorageKey, useUserPreference } from "../shell/userPreference";
import {
  clampListWidth,
  columnTemplate,
  DEFAULT_LIST_WIDTH,
  INBOX_SPLIT,
  LIST_MIN_WIDTH,
  PaneDivider,
  type PaneSplit,
  useListWidth,
} from "./PaneDivider";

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

// --- another host's split: Threads' list beside its record (dispatch://INFRA-6935, LS-4) -------

/** Threads' split as its host hands it: a preference of its own, a 904 px start, a 632 px floor
 *  for the list and a 636 px one for the record, the record's id and a name of its own. */
const THREADS: PaneSplit = {
  key: "issue.threads-list-width",
  label: "Resize the thread list",
  listFloor: 632,
  pane: "threads-record",
  paneFloor: 636,
  start: 904,
};

const THREADS_KEY = userPreferenceStorageKey("alice", "issue.threads-list-width");

/** A host's columns with its own split: the divider in a grid `grid` px wide where given, else
 *  in one happy-dom lays out nowhere. The host keeps the reader's width under its split's own
 *  preference itself, held to its split's floor, as Threads' view keeps its own
 *  (`useUserPreference`, `clampListWidth`); one that hands no split keeps the Inbox's. */
function HostColumns({ grid, split }: { grid?: number; split?: PaneSplit }): ReactNode {
  const kept = split ?? INBOX_SPLIT;
  const [width, setWidth] = useUserPreference<number>(
    kept.key,
    (stored) =>
      stored === null
        ? kept.start
        : clampListWidth(Number.parseFloat(stored), Number.POSITIVE_INFINITY, kept),
    (value) => String(value)
  );
  return (
    <div data-grid={grid === undefined ? undefined : String(grid)}>
      <PaneDivider onWidthChange={setWidth} split={split} width={width} />
      <span data-testid="width">{width}</span>
    </div>
  );
}

function renderHost(props: { grid?: number; split?: PaneSplit }): void {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  render(
    <QueryClientProvider client={client}>
      <HostColumns {...props} />
    </QueryClientProvider>
  );
}

/**
 * Lays out every grid a case marks (`data-grid`) as `data-grid` px wide, and the line's 8 px
 * margins each side (`mx-2`), which happy-dom does not; the line itself is 0 px wide there.
 * Answers what puts happy-dom's own layout back.
 */
function layOutGrids(): () => void {
  const style = document.createElement("style");
  style.textContent = ".mx-2{margin-left:8px;margin-right:8px}";
  document.head.appendChild(style);
  Object.defineProperty(HTMLDivElement.prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLDivElement) {
      return Number(this.dataset.grid ?? 0);
    },
  });
  return () => {
    Reflect.deleteProperty(HTMLDivElement.prototype, "clientWidth");
    style.remove();
  };
}

test("another host's line starts at its own width, keeps it under its own preference and puts it back there", async () => {
  const user = userEvent.setup();
  renderHost({ split: THREADS });
  const divider = screen.getByRole("separator", { name: "Resize the thread list" });
  expect(standsAt()).toBe(904);
  expect(divider).toHaveAttribute("aria-valuemin", "632");
  expect(divider).toHaveAttribute("aria-controls", "threads-record");
  expect(window.localStorage.getItem(THREADS_KEY)).toBeNull();
  divider.focus();
  await user.keyboard("{ArrowLeft}");
  expect(standsAt()).toBe(880);
  expect(window.localStorage.getItem(THREADS_KEY)).toBe("880");
  // The Inbox's own width is untouched.
  expect(window.localStorage.getItem(STORAGE_KEY)).toBeNull();
  await user.dblClick(divider);
  expect(standsAt()).toBe(904);
  expect(window.localStorage.getItem(THREADS_KEY)).toBe("904");
});

test("another host's list is never held under its own floor, and nonsense opens its own start", () => {
  window.localStorage.setItem(THREADS_KEY, "400");
  renderHost({ split: THREADS });
  expect(standsAt()).toBe(632);
  cleanup();

  window.localStorage.setItem(THREADS_KEY, "not a width");
  renderHost({ split: THREADS });
  expect(standsAt()).toBe(904);
  cleanup();

  // The Inbox's width, kept under its own preference, opens no other host's list.
  window.localStorage.clear();
  window.localStorage.setItem(STORAGE_KEY, "600");
  renderHost({ split: THREADS });
  expect(standsAt()).toBe(904);

  expect(clampListWidth(400, 1_000, THREADS)).toBe(632);
  expect(clampListWidth(1_200, 1_000, THREADS)).toBe(1_000);
  expect(clampListWidth(Number.NaN, 1_000, THREADS)).toBe(904);
});

test("the line leaves the pane its host's floor: 636 px for another host's, 480 px for the Inbox's", async () => {
  const user = userEvent.setup();
  const restore = layOutGrids();
  try {
    // A 1,600 px grid less the line's 16 px of margins and the record's 636 px floor.
    renderHost({ grid: 1_600, split: THREADS });
    const divider = screen.getByRole("separator", { name: "Resize the thread list" });
    expect(divider).toHaveAttribute("aria-valuemax", "948");
    divider.focus();
    await user.keyboard("{ArrowRight}{ArrowRight}{ArrowRight}");
    expect(standsAt()).toBe(948);
    cleanup();

    // The Inbox's, in the same grid: its pane's 480 px floor, its own name and pane.
    renderHost({ grid: 1_600 });
    const inbox = screen.getByRole("separator", { name: "Resize reading pane" });
    expect(inbox).toHaveAttribute("aria-valuemax", "1104");
    expect(inbox).toHaveAttribute("aria-valuemin", String(LIST_MIN_WIDTH));
    expect(inbox).toHaveAttribute("aria-controls", "inbox-pane");
  } finally {
    restore();
  }
});

test("the grid's columns hold the host's two floors, the Inbox's where it hands none", () => {
  expect(columnTemplate(500)).toBe("minmax(320px, 500px) auto minmax(480px, 1fr)");
  expect(columnTemplate(904, THREADS)).toBe("minmax(632px, 904px) auto minmax(636px, 1fr)");
});
