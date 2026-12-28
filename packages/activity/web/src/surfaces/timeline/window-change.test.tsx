import { expect, setSystemTime, test } from "bun:test";
import type { Selection } from "../../../../shared/contract";
import type { IssueRow, Timeline } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";
import {
  browserQueryTimers,
  pause,
  pendingWindow,
  readsOf,
  readTestMs,
  readWait,
  type WindowView,
  windowPage,
} from "../../../test/window-change";

// Before the page makes a query client: an answer that no page observes goes after 5 minutes.
const timers = browserQueryTimers();
const { render, waitFor, fireEvent } = await registerDom("http://activity.test/timeline");
// React DOM and the page must load after the DOM registration.
const { default: timeline } = await import("./index");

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
        { source: "read model", host: null, through: window.to, state: "complete", detail: null },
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

const page = windowPage(render, timeline, (url) => {
  const hours = url.searchParams.get("hours");
  const window = hours
    ? { from: new Date(end - Number(hours) * hour).toISOString(), to: new Date(end).toISOString() }
    : { from: url.searchParams.get("from") ?? "", to: url.searchParams.get("to") ?? "" };
  const timeline = answer(url.searchParams.get("project") ?? "", window);
  if (url.pathname === "/api/timeline/roles")
    return Response.json({ receipt: timeline.receipt, roles: [] });
  return Response.json(timeline);
});

// Each test reads its own project, so a read another test left on its way does not count here.
const at = (project: string, hours: 24 | 168): Selection => ({
  scope: { kind: "project", project },
  window: { hours },
});
/** A window of `hours` hours that ends `endsBefore` hours before the offered windows end. */
const custom = (project: string, hours: number, endsBefore: number): Selection => ({
  scope: { kind: "project", project },
  window: {
    from: new Date(end - (endsBefore + hours) * hour).toISOString(),
    to: new Date(end - endsBefore * hour).toISOString(),
  },
});
/** The page's sentence of linked sessions, which names the window's hours here. */
const sessions = (container: HTMLElement) =>
  [...container.querySelectorAll("main .scope-summary span")]
    .map(({ textContent }) => textContent)
    .find((text) => text?.endsWith("linked sessions"));
const reads = (urls: readonly URL[], project: string, hours: string) =>
  readsOf(urls, "/api/timeline", "project", project).filter(
    (url) => url.searchParams.get("hours") === hours
  );
/** Waits until the page has read ahead each offered window and has no read on its way. */
async function readAhead(view: WindowView, project: string) {
  await waitFor(() => expect(reads(page.answered, project, "24")).toHaveLength(1), readWait);
  await waitFor(() => expect(reads(page.answered, project, "168")).toHaveLength(1), readWait);
  await waitFor(() => expect(view.client.isFetching()).toBe(0), readWait);
}

// Fails if the page reads the other offered window before its own answer is on the page, never,
// or more than once.
test(
  "after its first answer, the Timeline reads the 7-day window ahead, once",
  async () => {
    page.hold((url) => url.searchParams.get("project") === "ONE");
    const view = page.open(at("ONE", 24));
    await waitFor(() => expect(reads(page.sent, "ONE", "24")).toHaveLength(1), readWait);
    // A read the page must not send while its first answer is held.
    await pause(100);
    expect(reads(page.sent, "ONE", "168")).toEqual([]);
    page.release();
    await waitFor(() => expect(sessions(view.container)).toBe("24 linked sessions"), readWait);
    await readAhead(view, "ONE");
    // A second read ahead the page must not send.
    await pause(200);
    expect(reads(page.sent, "ONE", "168")).toHaveLength(1);
    expect(reads(page.sent, "ONE", "24")).toHaveLength(1);
  },
  readTestMs
);

// Fails if a change to a window read ahead waits for a read, or sends one.
test(
  "a change to the window read ahead shows its data at once, with no read",
  async () => {
    const view = page.open(at("TWO", 24));
    await readAhead(view, "TWO");
    view.change(at("TWO", 168));
    expect(sessions(view.container)).toBe("168 linked sessions");
    expect(pendingWindow(view.container)).toBeUndefined();
    expect(view.container.querySelector(".loading")?.textContent).toBeUndefined();
    // A read the page must not send.
    await pause(200);
    expect(readsOf(page.sent, "/api/timeline", "project", "TWO")).toHaveLength(2);
  },
  readTestMs
);

// Fails if the page lets the answers read ahead go from the cache while the reader stays on one
// window for more than 5 minutes: a change after that would wait for a read.
test(
  "a window read ahead stays ready while the reader stays on another for 5 minutes",
  async () => {
    const view = page.open(at("SIX", 24));
    await readAhead(view, "SIX");
    timers.passFiveMinutes();
    view.change(at("SIX", 168));
    expect(sessions(view.container)).toBe("168 linked sessions");
    expect(pendingWindow(view.container)).toBeUndefined();
    // A read the page must not send.
    await pause(200);
    expect(readsOf(page.sent, "/api/timeline", "project", "SIX")).toHaveLength(2);
  },
  readTestMs
);

// Fails if a custom window does not read each offered window ahead, or if a zoom reads them again
// while they are in the cache, even when they are older than the 30 s an answer stays fresh.
test(
  "from a custom window the page reads each offered window ahead once, and zooms read none again",
  async () => {
    const view = page.open(custom("ZOOM", 48, 0));
    await waitFor(() => expect(sessions(view.container)).toBe("48 linked sessions"), readWait);
    await readAhead(view, "ZOOM");
    setSystemTime(new Date(Date.now() + 60_000));
    try {
      view.change(custom("ZOOM", 12, 6));
      await waitFor(() => expect(sessions(view.container)).toBe("12 linked sessions"), readWait);
      view.change(custom("ZOOM", 6, 9));
      await waitFor(() => expect(sessions(view.container)).toBe("6 linked sessions"), readWait);
      await waitFor(() => expect(view.client.isFetching()).toBe(0), readWait);
      // A read ahead the page must not send again.
      await pause(200);
    } finally {
      setSystemTime();
    }
    expect(reads(page.sent, "ZOOM", "24")).toHaveLength(1);
    expect(reads(page.sent, "ZOOM", "168")).toHaveLength(1);
  },
  readTestMs
);

// Fails if a change whose answer is not ready blanks the page, shows the old window's data as the
// new one, has a pending status that names another window than the one chosen, or keeps the
// pending state after the new data are on the page.
test(
  "a change whose answer is not ready keeps the old content, marked as old, until it comes",
  async () => {
    page.hold(
      (url) =>
        url.searchParams.get("project") === "THREE" && url.searchParams.get("hours") === "168"
    );
    const view = page.open(at("THREE", 24));
    await waitFor(() => expect(sessions(view.container)).toBe("24 linked sessions"), readWait);
    await waitFor(() => expect(reads(page.sent, "THREE", "168")).toHaveLength(1), readWait);
    view.change(at("THREE", 168));
    expect(sessions(view.container)).toBe("24 linked sessions");
    expect(view.container.querySelector("main")?.getAttribute("aria-busy")).toBe("true");
    expect(view.container.querySelector(".loading")?.textContent).toBeUndefined();
    const status = view.container.querySelector("[data-window-pending]")?.getAttribute("role");
    expect(status).toBe("status");
    expect(pendingWindow(view.container)).toBe("168");
    page.release();
    await waitFor(() => expect(sessions(view.container)).toBe("168 linked sessions"), readWait);
    expect(pendingWindow(view.container)).toBeUndefined();
    expect(view.container.querySelector("main")?.hasAttribute("aria-busy")).toBe(false);
  },
  readTestMs
);

// Fails if the old window's rows take a press while the new window is read: the press would read
// the new window's roles under a row of the old one. A browser gives an inert element neither a
// press nor the focus; the test can see the focus.
test(
  "while a change is read, the old window's rows take no press",
  async () => {
    page.hold(
      (url) => url.searchParams.get("project") === "ROWS" && url.searchParams.get("hours") === "168"
    );
    const view = page.open(at("ROWS", 24));
    await waitFor(() => expect(sessions(view.container)).toBe("24 linked sessions"), readWait);
    await waitFor(() => expect(reads(page.sent, "ROWS", "168")).toHaveLength(1), readWait);
    view.change(at("ROWS", 168));
    expect(view.container.querySelector("main")?.getAttribute("aria-busy")).toBe("true");
    const expand = (container: HTMLElement) =>
      container.querySelector<HTMLButtonElement>('button[aria-label="Expand ROWS-1"]');
    const old = expand(view.container);
    expect(old === null).toBe(false);
    expect(Boolean(old?.closest("[inert]"))).toBe(true);
    old?.focus();
    expect(document.activeElement === old).toBe(false);
    page.release();
    await waitFor(() => expect(sessions(view.container)).toBe("168 linked sessions"), readWait);
    // The new window's row takes the press, which reads its roles for the window it shows.
    const shown = expand(view.container);
    expect(shown === null).toBe(false);
    expect(Boolean(shown?.closest("[inert]"))).toBe(false);
    shown?.focus();
    expect(document.activeElement === shown).toBe(true);
    if (shown) fireEvent.click(shown);
    const roles = () => readsOf(page.sent, "/api/timeline/roles", "project", "ROWS");
    await waitFor(() => expect(roles()).toHaveLength(1), readWait);
    expect(roles()[0]?.searchParams.get("hours")).toBe("168");
    await waitFor(() => expect(view.client.isFetching()).toBe(0), readWait);
  },
  readTestMs
);

// Fails if a scope change leaves the old scope's read ahead on its way.
test(
  "a change of scope cancels the old scope's read ahead",
  async () => {
    page.hold(
      (url) =>
        url.searchParams.get("project") === "SEVEN" && url.searchParams.get("hours") === "168"
    );
    const view = page.open(at("SEVEN", 24));
    await waitFor(() => expect(reads(page.sent, "SEVEN", "168")).toHaveLength(1), readWait);
    const [ahead] = reads(page.sent, "SEVEN", "168");
    expect(ahead && page.signals.get(ahead)?.aborted).toBe(false);
    view.change(at("EIGHT", 24));
    expect(ahead && page.signals.get(ahead)?.aborted).toBe(true);
    page.release();
    await waitFor(() => expect(sessions(view.container)).toBe("24 linked sessions"), readWait);
    await readAhead(view, "EIGHT");
    expect(reads(page.answered, "SEVEN", "168")).toEqual([]);
  },
  readTestMs
);

// Fails if the page keeps the old content when the scope changes: it would show one scope's data
// under another scope's name.
test(
  "a change of scope shows the loading state, not the old scope's content",
  async () => {
    page.hold((url) => url.searchParams.get("project") === "FIVE");
    const view = page.open(at("FOUR", 24));
    await waitFor(() => expect(sessions(view.container)).toBe("24 linked sessions"), readWait);
    view.change(at("FIVE", 24));
    expect(sessions(view.container)).toBeUndefined();
    expect(pendingWindow(view.container)).toBeUndefined();
    expect(view.container.querySelector('.loading[role="status"]') !== null).toBe(true);
    page.release();
    await waitFor(() => expect(sessions(view.container)).toBe("24 linked sessions"), readWait);
    // The page's last reads, the read ahead, come before the file's afterAll removes the DOM.
    await readAhead(view, "FIVE");
  },
  readTestMs
);
