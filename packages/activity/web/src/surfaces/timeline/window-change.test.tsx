import { expect, setSystemTime, test } from "bun:test";
import type { Selection } from "../../../../shared/contract";
import {
  loadingSelector,
  minimapPlotClass,
  pendingAttribute,
  pressTargets,
  windowKey,
} from "../../../../shared/page-markers";
import type { IssueRow, Timeline } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";
import {
  browserQueryTimers,
  flushReadAhead,
  offeredSelections,
  pendingWindow,
  readsOf,
  type WindowView,
  windowPage,
} from "../../../test/window-change";
import { timelineReadPath } from "./first-read";

// Before the page makes a query client: an answer that no page observes goes after 5 minutes.
const timers = browserQueryTimers();
const { render, fireEvent, until, nativeFetch } = await registerDom(
  "http://activity.test/timeline"
);
// React DOM and the page must load after the DOM registration.
const { default: timeline, timelineRolesPath } = await import("./index");

const end = Date.parse("2026-01-08T00:00:00.000Z");
const hour = 3_600_000;
const generation = "window-generation";

/** The one issue row of the project ROWS: no activity, so the row has no chart of its own. */
const row: IssueRow = {
  key: "ROWS-1",
  title: null,
  status: null,
  sessions: 1,
  buckets: [],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
  marks: [],
};

/**
 * The first page of a project's Timeline over `window`: as many linked sessions as the window has
 * hours, and no rows but for the project ROWS.
 */
function answer(project: string, window: { from: string; to: string }): Timeline {
  return {
    receipt: {
      scope: { kind: "project", project },
      window,
      label: project,
      generation,
      publishedAt: window.to,
      refreshError: null,
      coverage: [
        {
          source: `Fixture total ${(Date.parse(window.to) - Date.parse(window.from)) / hour}`,
          host: null,
          through: window.to,
          state: "complete",
          detail: null,
        },
      ],
    },
    totals: {
      issues: project === "ROWS" ? 1 : 0,
      sessions: (Date.parse(window.to) - Date.parse(window.from)) / hour,
      timeByState: {},
      timeByPart: {
        work: 0,
        waiting: 0,
        stalled: 0,
        interrupted: 0,
        outsideClassifier: 0,
        residualGap: 0,
        unknown: 0,
      },
      partialWorkSessions: 0,
      activityThrough: window.to,
    },
    bucketMs: hour,
    density: [],
    issues: { rows: project === "ROWS" ? [row] : [], next: null },
  };
}

const page = windowPage({ render, nativeFetch }, timeline, (url) => {
  const hours = url.searchParams.get("hours");
  const window = hours
    ? { from: new Date(end - Number(hours) * hour).toISOString(), to: new Date(end).toISOString() }
    : { from: url.searchParams.get("from") ?? "", to: url.searchParams.get("to") ?? "" };
  const timeline = answer(url.searchParams.get("project") ?? "", window);
  if (url.pathname === timelineRolesPath)
    return Response.json({ receipt: timeline.receipt, roles: [] });
  return Response.json(timeline);
});

// Each test reads its own project, so a read another test left on its way does not count here.
function at(project: string, hours: 24 | 168): Selection {
  const offered = offeredSelections({ kind: "project", project });
  return (
    offered.find(({ window }) => "hours" in window && window.hours === hours) ??
    expect.unreachable()
  );
}
/** A window of `hours` hours that ends `endsBefore` hours before the offered windows end. */
const custom = (project: string, hours: number, endsBefore: number): Selection => ({
  scope: { kind: "project", project },
  window: {
    from: new Date(end - (endsBefore + hours) * hour).toISOString(),
    to: new Date(end - endsBefore * hour).toISOString(),
  },
});
function result(container: HTMLElement) {
  return container.textContent?.match(/Fixture total \d+/u)?.[0];
}
const reads = (urls: readonly URL[], project: string, hours: string) =>
  readsOf(urls, timelineReadPath, "project", project).filter(
    (url) => url.searchParams.get("hours") === hours
  );
/** Waits until the page has read ahead each offered window and has no read on its way. */
async function readAhead(view: WindowView, project: string) {
  await until(
    'reads(page.answered, project, "24") to match 1',
    () => reads(page.answered, project, "24").length === 1
  );
  await until(
    'reads(page.answered, project, "168") to match 1',
    () => reads(page.answered, project, "168").length === 1
  );
  await until("view.client.isFetching() to match 0", () => view.client.isFetching() === 0);
}

// Fails if the page reads the other offered window before its own answer is on the page, never,
// or more than once.
test("after its first answer, the Timeline reads the 7-day window ahead, once", async () => {
  page.hold((url) => url.searchParams.get("project") === "ONE");
  const view = page.open(at("ONE", 24));
  await until(
    'reads(page.sent, "ONE", "24") to match 1',
    () => reads(page.sent, "ONE", "24").length === 1
  );
  // A read the page must not send while its first answer is held.
  await flushReadAhead();
  expect(reads(page.sent, "ONE", "168")).toEqual([]);
  page.release();
  await until(
    'result(view.container) to match "Fixture total 24"',
    () => result(view.container) === "Fixture total 24"
  );
  await readAhead(view, "ONE");
  // A second read ahead the page must not send.
  await flushReadAhead();
  expect(reads(page.sent, "ONE", "168")).toHaveLength(1);
  expect(reads(page.sent, "ONE", "24")).toHaveLength(1);
});

// Fails if a change to a window read ahead waits for a read, or sends one.
test("a change to the window read ahead shows its data at once, with no read", async () => {
  const view = page.open(at("TWO", 24));
  await readAhead(view, "TWO");
  view.change(at("TWO", 168));
  expect(result(view.container)).toBe("Fixture total 168");
  expect(pendingWindow(view.container)).toBeUndefined();
  expect(view.container.querySelector(loadingSelector)?.textContent).toBeUndefined();
  // A read the page must not send.
  await flushReadAhead();
  expect(readsOf(page.sent, timelineReadPath, "project", "TWO")).toHaveLength(2);
});

// Fails if the page lets the answers read ahead go from the cache while the reader stays on one
// window for more than 5 minutes: a change after that would wait for a read.
test("a window read ahead stays ready while the reader stays on another for 5 minutes", async () => {
  const view = page.open(at("SIX", 24));
  await readAhead(view, "SIX");
  timers.moveClock(300_000);
  view.change(at("SIX", 168));
  expect(result(view.container)).toBe("Fixture total 168");
  expect(pendingWindow(view.container)).toBeUndefined();
  await until(
    "the stale Timeline to refresh",
    () => reads(page.answered, "SIX", "168").length === 2
  );
  expect(reads(page.sent, "SIX", "168").map((url) => page.tags.get(url)?.role)).toEqual([
    "ahead",
    "refresh",
  ]);
});

// Fails if a custom window does not read each offered window ahead, or if a zoom reads them again
// while they are in the cache, even when they are older than the 30 s an answer stays fresh.
test("from a custom window the page reads each offered window ahead once, and zooms read none again", async () => {
  const view = page.open(custom("ZOOM", 48, 0));
  await until(
    'result(view.container) to match "Fixture total 48"',
    () => result(view.container) === "Fixture total 48"
  );
  await readAhead(view, "ZOOM");
  setSystemTime(new Date(Date.now() + 60_000));
  try {
    view.change(custom("ZOOM", 12, 6));
    await until(
      'result(view.container) to match "Fixture total 12"',
      () => result(view.container) === "Fixture total 12"
    );
    view.change(custom("ZOOM", 6, 9));
    await until(
      'result(view.container) to match "Fixture total 6"',
      () => result(view.container) === "Fixture total 6"
    );
    await until("view.client.isFetching() to match 0", () => view.client.isFetching() === 0);
    // A read ahead the page must not send again.
    await flushReadAhead();
  } finally {
    setSystemTime();
  }
  expect(reads(page.sent, "ZOOM", "24")).toHaveLength(1);
  expect(reads(page.sent, "ZOOM", "168")).toHaveLength(1);
});

// Fails if a change whose answer is not ready blanks the page, shows the old window's data as the
// new one, has a pending status that names another window than the one chosen, or keeps the
// pending state after the new data are on the page.
test("a change whose answer is not ready keeps the old content, marked as old, until it comes", async () => {
  page.hold(
    (url) => url.searchParams.get("project") === "THREE" && url.searchParams.get("hours") === "168"
  );
  const view = page.open(at("THREE", 24));
  await until(
    'result(view.container) to match "Fixture total 24"',
    () => result(view.container) === "Fixture total 24"
  );
  await until(
    'reads(page.sent, "THREE", "168") to match 1',
    () => reads(page.sent, "THREE", "168").length === 1
  );
  view.change(at("THREE", 168));
  expect(result(view.container)).toBe("Fixture total 24");
  expect(view.container.querySelector("main")?.getAttribute("aria-busy")).toBe("true");
  expect(view.container.querySelector(loadingSelector)?.textContent).toBeUndefined();
  const status = view.container.querySelector(`[${pendingAttribute}]`)?.getAttribute("role");
  expect(status).toBe("status");
  expect(pendingWindow(view.container)).toBe(windowKey(at("THREE", 168).window));
  page.release();
  await until(
    'result(view.container) to match "Fixture total 168"',
    () => result(view.container) === "Fixture total 168"
  );
  expect(pendingWindow(view.container)).toBeUndefined();
  expect(view.container.querySelector("main")?.hasAttribute("aria-busy")).toBe(false);
});

// Fails if the old window's rows take a press while the new window is read: the press would read
// the new window's roles under a row of the old one. A browser gives an inert element neither a
// press nor the focus; the test can see the focus.
test("while a change is read, the old window's rows take no press", async () => {
  page.hold(
    (url) => url.searchParams.get("project") === "ROWS" && url.searchParams.get("hours") === "168"
  );
  const view = page.open(at("ROWS", 24));
  await until(
    'result(view.container) to match "Fixture total 24"',
    () => result(view.container) === "Fixture total 24"
  );
  await until(
    'reads(page.sent, "ROWS", "168") to match 1',
    () => reads(page.sent, "ROWS", "168").length === 1
  );
  const chart = () => view.container.querySelector(`.${minimapPlotClass}`)?.closest('[role="img"]');
  await until("the initial minimap to render", () => chart() != null);
  expect(chart()?.hasAttribute("aria-disabled")).toBe(false);
  view.change(at("ROWS", 168));
  expect(chart()?.getAttribute("aria-disabled")).toBe("true");
  expect(view.container.querySelector("main")?.getAttribute("aria-busy")).toBe("true");
  const expand = (container: HTMLElement) =>
    container.querySelector<HTMLButtonElement>(
      pressTargets.timeline.row?.other[0] ?? expect.unreachable()
    );
  const old = expand(view.container);
  expect(old === null).toBe(false);
  expect(Boolean(old?.closest("[inert]"))).toBe(true);
  old?.focus();
  expect(document.activeElement === old).toBe(false);
  page.release();
  await until(
    'result(view.container) to match "Fixture total 168"',
    () => result(view.container) === "Fixture total 168"
  );
  // The new window's row takes the press, which reads its roles for the window it shows.
  const shown = expand(view.container);
  expect(shown === null).toBe(false);
  expect(Boolean(shown?.closest("[inert]"))).toBe(false);
  shown?.focus();
  expect(document.activeElement === shown).toBe(true);
  if (shown) fireEvent.click(shown);
  const roles = () => readsOf(page.sent, timelineRolesPath, "project", "ROWS");
  await until("roles() to match 1", () => roles().length === 1);
  expect(roles()[0]?.searchParams.get("hours")).toBe("168");
  await until("view.client.isFetching() to match 0", () => view.client.isFetching() === 0);
});

// Fails if a scope change leaves the old scope's read ahead on its way.
test("a change of scope cancels the old scope's read ahead", async () => {
  page.hold(
    (url) => url.searchParams.get("project") === "SEVEN" && url.searchParams.get("hours") === "168"
  );
  const view = page.open(at("SEVEN", 24));
  await until(
    'reads(page.sent, "SEVEN", "168") to match 1',
    () => reads(page.sent, "SEVEN", "168").length === 1
  );
  const [ahead] = reads(page.sent, "SEVEN", "168");
  expect(ahead && page.signals.get(ahead)?.aborted).toBe(false);
  view.change(at("EIGHT", 24));
  expect(ahead && page.signals.get(ahead)?.aborted).toBe(true);
  page.release();
  await until(
    'result(view.container) to match "Fixture total 24"',
    () => result(view.container) === "Fixture total 24"
  );
  await readAhead(view, "EIGHT");
  expect(reads(page.answered, "SEVEN", "168")).toEqual([]);
});

// Fails if the page keeps the old content when the scope changes: it would show one scope's data
// under another scope's name.
test("a change of scope shows the loading state, not the old scope's content", async () => {
  page.hold((url) => url.searchParams.get("project") === "FIVE");
  const view = page.open(at("FOUR", 24));
  await until(
    'result(view.container) to match "Fixture total 24"',
    () => result(view.container) === "Fixture total 24"
  );
  view.change(at("FIVE", 24));
  expect(result(view.container)).toBeUndefined();
  expect(pendingWindow(view.container)).toBeUndefined();
  expect(view.container.querySelector(loadingSelector) !== null).toBe(true);
  page.release();
  await until(
    'result(view.container) to match "Fixture total 24"',
    () => result(view.container) === "Fixture total 24"
  );
  // The page's last reads, the read ahead, come before the file's afterAll removes the DOM.
  await readAhead(view, "FIVE");
});

test("a custom window's pending marker identifies its exact bounds", async () => {
  const view = page.open(at("CUSTOM", 24));
  await until("the initial window to draw", () => result(view.container) === "Fixture total 24");
  const target = custom("CUSTOM", 12, 6);
  page.hold((url) => url.searchParams.get("project") === "CUSTOM" && url.searchParams.has("from"));
  view.change(target);
  expect(pendingWindow(view.container)).toBe(windowKey(target.window));
  const request = page.sent.find(
    (url) => url.searchParams.get("project") === "CUSTOM" && url.searchParams.has("from")
  );
  expect(page.tags.get(request ?? expect.unreachable())).toEqual({
    role: "custom",
    attempt: 1,
    window: windowKey(target.window),
  });
  page.release();
  await until("the custom window to draw", () => result(view.container) === "Fixture total 12");
  expect(pendingWindow(view.container)).toBeUndefined();
});
