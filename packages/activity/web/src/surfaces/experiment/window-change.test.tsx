import { expect, test } from "bun:test";
import type { Experiment, ExperimentList } from "../../../../server/surfaces/experiment/contract";
import type { Receipt, Scope, Selection } from "../../../../shared/contract";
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
const { render, waitFor } = await registerDom("http://activity.test/experiment");
// React DOM and the page must load after the DOM registration.
const { default: experiment } = await import("./index");

const end = Date.parse("2026-01-08T00:00:00.000Z");

function receipt(scope: Scope, hours: number): Receipt {
  const window = {
    from: new Date(end - hours * 3_600_000).toISOString(),
    to: new Date(end).toISOString(),
  };
  return {
    scope,
    window,
    label: "experiment",
    generation: "window-generation",
    publishedAt: window.to,
    refreshError: null,
    coverage: [
      { source: "read model", host: null, through: window.to, state: "complete", detail: null },
    ],
  };
}

/** The chosen experiment over `hours`, with `hours` sessions and nothing else known. */
function chosen(id: string, hours: number): Experiment {
  return {
    receipt: receipt({ kind: "experiments", ids: [id] }, hours),
    graded: {
      repositories: [],
      functionsAdded: null,
      pointsAdded: null,
      coversWindow: false,
      reason: "No grades in the window.",
    },
    delivered: {
      rule: "By title.",
      repositories: [],
      counts: { proof: 0, link: 0, other: 0 },
      days: [],
      pulls: [],
    },
    roles: [],
    total: { sessions: hours, parts: null },
    workPerFunctionMs: null,
    tools: null,
    cost: null,
    others: null,
    notes: [],
  };
}

/** The list of experiments over `hours`: one, named after the window. */
function list(hours: number): ExperimentList {
  return {
    receipt: receipt({ kind: "all" }, hours),
    experiments: [{ id: `listed-${hours}`, sessions: hours, repository: true }],
  };
}

const page = windowPage(render, experiment, (url) => {
  const hours = Number(url.searchParams.get("hours") ?? 0);
  return Response.json(
    url.pathname === "/api/experiment/list"
      ? list(hours)
      : chosen(url.searchParams.get("experiment") ?? "", hours)
  );
});

// Each test reads its own experiment, so a read another test left on its way does not count here.
const at = (id: string, hours: 24 | 168): Selection => ({
  scope: { kind: "experiments", ids: [id] },
  window: { hours },
});
/** The summary's sentence of sessions, which names the window's hours here. */
const sessions = (container: HTMLElement) =>
  container
    .querySelector('main section[aria-label="Summary"]')
    ?.textContent?.match(/\d+ sessions/)?.[0];
const reads = (urls: readonly URL[], id: string, hours: string) =>
  readsOf(urls, "/api/experiment", "experiment", id).filter(
    (url) => url.searchParams.get("hours") === hours
  );
const lists = (urls: readonly URL[], hours: string) =>
  readsOf(urls, "/api/experiment/list", "hours", hours);
/** Waits until the page at `id` over 24 hours has read the 7-day window ahead and has no read on its way. */
async function readAhead(view: WindowView, id: string) {
  await waitFor(() => expect(reads(page.answered, id, "168")).toHaveLength(1), readWait);
  await waitFor(() => expect(view.client.isFetching()).toBe(0), readWait);
}

// Fails if the page reads the other offered window before its own answer is on the page, never,
// or more than once.
test(
  "after its first answer, the Experiment page reads the 7-day window ahead, once",
  async () => {
    page.hold((url) => url.searchParams.get("experiment") === "one");
    const view = page.open(at("one", 24));
    await waitFor(() => expect(reads(page.sent, "one", "24")).toHaveLength(1), readWait);
    // A read the page must not send while its first answer is held.
    await pause(100);
    expect(reads(page.sent, "one", "168")).toEqual([]);
    page.release();
    await waitFor(() => expect(sessions(view.container)).toBe("24 sessions"), readWait);
    await readAhead(view, "one");
    // A second read ahead the page must not send.
    await pause(200);
    expect(reads(page.sent, "one", "168")).toHaveLength(1);
    expect(reads(page.sent, "one", "24")).toHaveLength(1);
  },
  readTestMs
);

// Fails if a change to a window read ahead waits for a read, or sends one.
test(
  "a change to the window read ahead shows its data at once, with no read",
  async () => {
    const view = page.open(at("two", 24));
    await readAhead(view, "two");
    view.change(at("two", 168));
    expect(sessions(view.container)).toBe("168 sessions");
    expect(pendingWindow(view.container)).toBeUndefined();
    expect(view.container.querySelector(".loading")?.textContent).toBeUndefined();
    // A read the page must not send.
    await pause(200);
    expect(readsOf(page.sent, "/api/experiment", "experiment", "two")).toHaveLength(2);
  },
  readTestMs
);

// Fails if the page lets the answers read ahead go from the cache while the reader stays on one
// window for more than 5 minutes: a change after that would wait for a read.
test(
  "a window read ahead stays ready while the reader stays on another for 5 minutes",
  async () => {
    const view = page.open(at("six", 24));
    await readAhead(view, "six");
    timers.passFiveMinutes();
    view.change(at("six", 168));
    expect(sessions(view.container)).toBe("168 sessions");
    expect(pendingWindow(view.container)).toBeUndefined();
    // A read the page must not send.
    await pause(200);
    expect(readsOf(page.sent, "/api/experiment", "experiment", "six")).toHaveLength(2);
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
        url.searchParams.get("experiment") === "three" && url.searchParams.get("hours") === "168"
    );
    const view = page.open(at("three", 24));
    await waitFor(() => expect(sessions(view.container)).toBe("24 sessions"), readWait);
    await waitFor(() => expect(reads(page.sent, "three", "168")).toHaveLength(1), readWait);
    view.change(at("three", 168));
    expect(sessions(view.container)).toBe("24 sessions");
    expect(view.container.querySelector("main")?.getAttribute("aria-busy")).toBe("true");
    expect(view.container.querySelector(".loading")?.textContent).toBeUndefined();
    const status = view.container.querySelector("[data-window-pending]")?.getAttribute("role");
    expect(status).toBe("status");
    expect(pendingWindow(view.container)).toBe("168");
    page.release();
    await waitFor(() => expect(sessions(view.container)).toBe("168 sessions"), readWait);
    expect(pendingWindow(view.container)).toBeUndefined();
    expect(view.container.querySelector("main")?.hasAttribute("aria-busy")).toBe(false);
  },
  readTestMs
);

// Fails if a scope change, or leaving the page, leaves a read ahead on its way.
test(
  "a change of scope, and leaving the page, cancel the read ahead on its way",
  async () => {
    page.hold(
      (url) =>
        ["seven", "eight"].includes(url.searchParams.get("experiment") ?? "") &&
        url.searchParams.get("hours") === "168"
    );
    const view = page.open(at("seven", 24));
    await waitFor(() => expect(reads(page.sent, "seven", "168")).toHaveLength(1), readWait);
    const [old] = reads(page.sent, "seven", "168");
    expect(old && page.signals.get(old)?.aborted).toBe(false);
    view.change(at("eight", 24));
    expect(old && page.signals.get(old)?.aborted).toBe(true);
    await waitFor(() => expect(sessions(view.container)).toBe("24 sessions"), readWait);
    await waitFor(() => expect(reads(page.sent, "eight", "168")).toHaveLength(1), readWait);
    const [left] = reads(page.sent, "eight", "168");
    expect(left && page.signals.get(left)?.aborted).toBe(false);
    view.unmount();
    expect(left && page.signals.get(left)?.aborted).toBe(true);
    page.release();
    expect(reads(page.answered, "seven", "168")).toEqual([]);
    expect(reads(page.answered, "eight", "168")).toEqual([]);
  },
  readTestMs
);

// Fails if the page keeps the old content when the scope changes: it would show one experiment's
// data under another experiment's name.
test(
  "a change of scope shows the loading state, not the old scope's content",
  async () => {
    page.hold((url) => url.searchParams.get("experiment") === "five");
    const view = page.open(at("four", 24));
    await waitFor(() => expect(sessions(view.container)).toBe("24 sessions"), readWait);
    view.change(at("five", 24));
    expect(sessions(view.container)).toBeUndefined();
    expect(pendingWindow(view.container)).toBeUndefined();
    expect(view.container.querySelector('.loading[role="status"]') !== null).toBe(true);
    page.release();
    await waitFor(() => expect(sessions(view.container)).toBe("24 sessions"), readWait);
    await readAhead(view, "five");
  },
  readTestMs
);

// Fails if the list of experiments, the page's first read when no experiment is chosen, is not
// read ahead, or a change to the window read ahead waits for a read or sends one.
test(
  "with no experiment chosen, a change to the window read ahead shows its list at once",
  async () => {
    const all: Selection = { scope: { kind: "all" }, window: { hours: 24 } };
    const before = lists(page.sent, "168").length;
    const view = page.open(all);
    await waitFor(() => expect(view.container.textContent).toContain("listed-24"), readWait);
    await waitFor(() => expect(lists(page.answered, "168")).toHaveLength(before + 1), readWait);
    await waitFor(() => expect(view.client.isFetching()).toBe(0), readWait);
    const listReads = () => page.sent.filter(({ pathname }) => pathname === "/api/experiment/list");
    const sent = listReads().length;
    view.change({ ...all, window: { hours: 168 } });
    expect(view.container.textContent).toContain("listed-168");
    expect(pendingWindow(view.container)).toBeUndefined();
    // A read the page must not send.
    await pause(200);
    expect(listReads()).toHaveLength(sent);
  },
  readTestMs
);
