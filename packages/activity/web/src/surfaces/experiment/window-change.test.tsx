import { expect, spyOn, test } from "bun:test";
import {
  type Experiment,
  type ExperimentList,
  experimentListParameters,
} from "../../../../server/surfaces/experiment/contract";
import {
  type Receipt,
  type Scope,
  type Selection,
  selectionFrom,
} from "../../../../shared/contract";
import {
  contentWindowAttribute,
  loadingSelector,
  pendingAttribute,
  windowKey,
} from "../../../../shared/page-markers";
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
import { experimentFirstRead, experimentListLimit } from "./first-read";

// Before the page makes a query client: an answer that no page observes goes after 5 minutes.
const timers = browserQueryTimers();
const { fireEvent, render, until, within } = await registerDom("http://activity.test/experiment");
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
  const answered = receipt({ kind: "experiments", ids: [id] }, hours);
  return {
    receipt: answered,
    graded: {
      repositories: [],
      functionsAdded: null,
      pointsAdded: null,
      coversWindow: false,
      reason: "No grades in the window.",
    },
    record: { metrics: [], runs: [], reason: "this fixture reads no record" },
    delivered: {
      rule: "By title.",
      repositories: [],
      merges: 0,
      proofs: 0,
      proofChanges: 0,
      unknown: 0,
      reason: null,
      days: [],
      pulls: [],
      commits: [],
    },
    roles: [],
    total: { sessions: hours, parts: null, unmeasured: 0 },
    perProof: {
      workMs: null,
      workMsReason: "no delivered proof in the window",
      usd: null,
      usdReason: "no delivered proof in the window",
      proofs: 0,
    },
    tools: { state: "notRead", hosts: [], reason: "this fixture reads no calls" },
    cost: null,
    others: null,
    sources: {
      sessions: { observedAt: answered.publishedAt, reason: null },
      calls: { observedAt: null, reason: null },
      merges: { observedAt: null, reason: null },
      grades: { observedAt: null, reason: null },
      record: { observedAt: null, version: null, reason: null },
    },
    notes: [`Fixture result ${hours}`],
  };
}

/**
 * The list of experiments over `hours`, one more than a page long: the first page holds one named
 * after the window, and the page at `offset` past it holds one named after the window and "later".
 */
function list(hours: number, offset: number): ExperimentList {
  const answered = receipt({ kind: "all" }, hours);
  const id = offset === 0 ? `listed-${hours}` : `listed-${hours}-later`;
  return {
    items: [{ label: id, experiment: id, sessions: hours, sessions_unknown: null }],
    total: experimentListLimit + 1,
    limit: experimentListLimit,
    offset,
    window: answered.window,
    total_unknown: null,
  };
}

const page = windowPage({ render }, experiment, (url) => {
  // The list read carries the paging parameters the server declares for its route.
  const { window } = selectionFrom(url.searchParams, experimentListParameters);
  const hours =
    "hours" in window
      ? window.hours
      : (Date.parse(window.to) - Date.parse(window.from)) / 3_600_000;
  return Response.json(
    url.pathname === selectedRead
      ? chosen(url.searchParams.get("experiment") ?? "", hours)
      : list(hours, Number(url.searchParams.get("offset") ?? 0))
  );
});

// Each test reads its own experiment, so a read another test left on its way does not count here.
function at(id: string, hours: 24 | 168): Selection {
  const offered = offeredSelections({ kind: "experiments", ids: [id] });
  return (
    offered.find(({ window }) => "hours" in window && window.hours === hours) ??
    expect.unreachable()
  );
}
function result(container: HTMLElement) {
  return container.textContent?.match(/Fixture result \d+/u)?.[0];
}
const selectedRead = experimentFirstRead.read({
  scope: { kind: "experiments", ids: ["chosen"] },
  window: { hours: 24 },
}).path;
const listRead = experimentFirstRead.read({ scope: { kind: "all" }, window: { hours: 24 } }).path;
const reads = (urls: readonly URL[], id: string, hours: string) =>
  readsOf(urls, selectedRead, "experiment", id).filter(
    (url) => url.searchParams.get("hours") === hours
  );
const lists = (urls: readonly URL[], hours: string) => readsOf(urls, listRead, "hours", hours);
/** Waits until the page at `id` over 24 hours has read the 7-day window ahead and has no read on its way. */
async function readAhead(view: WindowView, id: string) {
  await until(
    'reads(page.answered, id, "168") to match 1',
    () => reads(page.answered, id, "168").length === 1
  );
  await until("view.client.isFetching() to match 0", () => view.client.isFetching() === 0);
}

// Fails if the page reads the other offered window before its own answer is on the page, never,
// or more than once.
test("after its first answer, the Experiment page reads the 7-day window ahead, once", async () => {
  page.hold((url) => url.searchParams.get("experiment") === "one");
  const view = page.open(at("one", 24));
  await until(
    'reads(page.sent, "one", "24") to match 1',
    () => reads(page.sent, "one", "24").length === 1
  );
  // A read the page must not send while its first answer is held.
  await flushReadAhead();
  expect(reads(page.sent, "one", "168")).toEqual([]);
  page.release();
  await until(
    'result(view.container) to match "Fixture result 24"',
    () => result(view.container) === "Fixture result 24"
  );
  await readAhead(view, "one");
  // A second read ahead the page must not send.
  await flushReadAhead();
  expect(reads(page.sent, "one", "168")).toHaveLength(1);
  expect(reads(page.sent, "one", "24")).toHaveLength(1);
});

// Fails if a change to a window read ahead waits for a read, or sends one.
test("a change to the window read ahead shows its data at once, with no read", async () => {
  const view = page.open(at("two", 24));
  await readAhead(view, "two");
  view.change(at("two", 168));
  expect(result(view.container)).toBe("Fixture result 168");
  expect(pendingWindow(view.container)).toBeUndefined();
  expect(view.container.querySelector(loadingSelector)?.textContent).toBeUndefined();
  // A read the page must not send.
  await flushReadAhead();
  expect(readsOf(page.sent, selectedRead, "experiment", "two")).toHaveLength(2);
});

test.each([29_999, 30_000])("a cached answer at %i ms draws immediately", async (age) => {
  timers.moveClock(0);
  const id = `age-${age}`;
  const target = at(id, 168);
  const view = page.open(at(id, 24));
  await readAhead(view, id);
  timers.moveClock(age);
  view.change(target);
  expect(view.container.querySelector("main")?.getAttribute(contentWindowAttribute)).toBe(
    windowKey(target.window)
  );
  expect(pendingWindow(view.container)).toBeUndefined();
  if (age === 30_000) {
    await until("the stale window to refresh", () => reads(page.answered, id, "168").length === 2);
  }
  await flushReadAhead();
  const roles = reads(page.sent, id, "168").map((url) => page.tags.get(url)?.role);
  expect(roles).toEqual(age === 30_000 ? ["ahead", "refresh"] : ["ahead"]);
});

test("reconnecting at 30 seconds refreshes both observed windows once", async () => {
  timers.moveClock(0);
  const id = "online";
  const view = page.open(at(id, 24));
  await readAhead(view, id);
  const before = page.sent.length;
  timers.moveClock(30_000);
  window.dispatchEvent(new Event("offline"));
  window.dispatchEvent(new Event("online"));
  const sent = () => readsOf(page.sent.slice(before), selectedRead, "experiment", id);
  await until("both windows to refresh on reconnect", () => sent().length === 2);
  await until("reconnected reads to finish", () => view.client.isFetching() === 0);
  await flushReadAhead();
  expect(
    sent()
      .map((url) => page.tags.get(url))
      .sort((a, b) => (a?.window ?? "").localeCompare(b?.window ?? ""))
  ).toEqual([
    { role: "refresh", attempt: 1, window: windowKey(at(id, 168).window) },
    { role: "refresh", attempt: 1, window: windowKey(at(id, 24).window) },
  ]);
});

test("invalidating a fresh answer does not tag the refetch as refresh", async () => {
  timers.moveClock(0);
  const id = "invalidate";
  const view = page.open(at(id, 24));
  await readAhead(view, id);
  view.change(at(id, 168));
  const before = page.sent.length;
  await view.client.invalidateQueries({ type: "active" });
  const sent = reads(page.sent.slice(before), id, "168");
  expect(sent).toHaveLength(1);
  expect(page.tags.get(sent[0] ?? expect.unreachable())?.role).toBe("window");
});

test("read ahead waits for the first content frame", async () => {
  const callback = Promise.withResolvers<FrameRequestCallback>();
  const frame = spyOn(globalThis, "requestAnimationFrame").mockImplementation((draw) => {
    callback.resolve(draw);
    return 1;
  });
  try {
    const id = "held-frame";
    const view = page.open(at(id, 24));
    await until(
      "the Experiment to draw and schedule its frame",
      () => result(view.container) === "Fixture result 24" && frame.mock.calls.length > 0
    );
    const turn = Promise.withResolvers<void>();
    setImmediate(turn.resolve);
    await turn.promise;
    expect(reads(page.sent, id, "168")).toHaveLength(0);
    const draw = await callback.promise;
    draw(performance.now());
    await readAhead(view, id);
  } finally {
    frame.mockRestore();
  }
});

// Fails if a change whose answer is not ready blanks the page, shows the old window's data as the
// new one, has a pending status that names another window than the one chosen, or keeps the
// pending state after the new data are on the page.
test("a change whose answer is not ready keeps the old content, marked as old, until it comes", async () => {
  page.hold(
    (url) =>
      url.searchParams.get("experiment") === "three" && url.searchParams.get("hours") === "168"
  );
  const view = page.open(at("three", 24));
  await until(
    'result(view.container) to match "Fixture result 24"',
    () => result(view.container) === "Fixture result 24"
  );
  await until(
    'reads(page.sent, "three", "168") to match 1',
    () => reads(page.sent, "three", "168").length === 1
  );
  view.change(at("three", 168));
  expect(result(view.container)).toBe("Fixture result 24");
  expect(view.container.querySelector("main")?.getAttribute("aria-busy")).toBe("true");
  const drawn = [...view.container.querySelectorAll("main section")];
  expect(drawn.length).toBeGreaterThan(0);
  const live = drawn.filter((section) => section.closest("[inert]") === null);
  expect(live.map((section) => section.outerHTML.slice(0, 120))).toEqual([]);
  expect(view.container.querySelector(loadingSelector)?.textContent).toBeUndefined();
  const status = view.container.querySelector(`[${pendingAttribute}]`)?.getAttribute("role");
  expect(status).toBe("status");
  expect(pendingWindow(view.container)).toBe(windowKey(at("three", 168).window));
  page.release();
  await until(
    'result(view.container) to match "Fixture result 168"',
    () => result(view.container) === "Fixture result 168"
  );
  expect(pendingWindow(view.container)).toBeUndefined();
  expect(view.container.querySelector("main")?.hasAttribute("aria-busy")).toBe(false);
});

test("a custom Experiment window stays pending with its exact bounds and sends a custom read", async () => {
  const id = "custom";
  const initial = at(id, 24);
  const window = { from: "2026-01-07T12:00:00.000Z", to: "2026-01-08T00:00:00.000Z" };
  const view = page.open(initial);
  try {
    await readAhead(view, id);
    page.hold((url) => url.searchParams.get("experiment") === id && url.searchParams.has("from"));
    view.change({ ...initial, window });
    expect(pendingWindow(view.container)).toBe(windowKey(window));
    expect(result(view.container)).toBe("Fixture result 24");
    const request = await until("the custom Experiment read to start", () =>
      readsOf(page.sent, selectedRead, "experiment", id).find((url) => url.searchParams.has("from"))
    );
    expect([request.searchParams.get("from"), request.searchParams.get("to")]).toEqual([
      window.from,
      window.to,
    ]);
    expect(page.tags.get(request)).toEqual({
      role: "custom",
      attempt: 1,
      window: windowKey(window),
    });
    page.release();
    await until(
      "the custom Experiment window to draw",
      () => result(view.container) === "Fixture result 12"
    );
    expect(pendingWindow(view.container)).toBeUndefined();
    expect(view.container.querySelector("main")?.getAttribute(contentWindowAttribute)).toBe(
      windowKey(window)
    );
  } finally {
    view.unmount();
    page.release();
  }
});

// Fails if a scope change, or leaving the page, leaves a read ahead on its way.
test("a change of scope, and leaving the page, cancel the read ahead on its way", async () => {
  page.hold(
    (url) =>
      ["seven", "eight"].includes(url.searchParams.get("experiment") ?? "") &&
      url.searchParams.get("hours") === "168"
  );
  const view = page.open(at("seven", 24));
  await until(
    'reads(page.sent, "seven", "168") to match 1',
    () => reads(page.sent, "seven", "168").length === 1
  );
  const [old] = reads(page.sent, "seven", "168");
  expect(old && page.signals.get(old)?.aborted).toBe(false);
  view.change(at("eight", 24));
  expect(old && page.signals.get(old)?.aborted).toBe(true);
  await until(
    'result(view.container) to match "Fixture result 24"',
    () => result(view.container) === "Fixture result 24"
  );
  await until(
    'reads(page.sent, "eight", "168") to match 1',
    () => reads(page.sent, "eight", "168").length === 1
  );
  const [left] = reads(page.sent, "eight", "168");
  expect(left && page.signals.get(left)?.aborted).toBe(false);
  view.unmount();
  expect(left && page.signals.get(left)?.aborted).toBe(true);
  page.release();
  expect(reads(page.answered, "seven", "168")).toEqual([]);
  expect(reads(page.answered, "eight", "168")).toEqual([]);
});

// Fails if the page keeps the old content when the scope changes: it would show one experiment's
// data under another experiment's name.
test("a change of scope shows the loading state, not the old scope's content", async () => {
  page.hold((url) => url.searchParams.get("experiment") === "five");
  const view = page.open(at("four", 24));
  await until(
    'result(view.container) to match "Fixture result 24"',
    () => result(view.container) === "Fixture result 24"
  );
  view.change(at("five", 24));
  expect(result(view.container)).toBeUndefined();
  expect(pendingWindow(view.container)).toBeUndefined();
  expect(view.container.querySelector(loadingSelector) !== null).toBe(true);
  page.release();
  await until(
    'result(view.container) to match "Fixture result 24"',
    () => result(view.container) === "Fixture result 24"
  );
  await readAhead(view, "five");
});

// Fails if the list of experiments, the page's first read when no experiment is chosen, is not
// read ahead, or a change to the window read ahead waits for a read or sends one.
test("with no experiment chosen, a change to the window read ahead shows its list at once", async () => {
  const all: Selection = { scope: { kind: "all" }, window: { hours: 24 } };
  const before = lists(page.sent, "168").length;
  const view = page.open(all);
  await until(
    'view.container.textContent to match "listed-24"',
    () => view.container.textContent?.includes("listed-24") === true
  );
  await until(
    'lists(page.answered, "168") to match before + 1',
    () => lists(page.answered, "168").length === before + 1
  );
  await until("view.client.isFetching() to match 0", () => view.client.isFetching() === 0);
  const listReads = () => page.sent.filter(({ pathname }) => pathname === listRead);
  const sent = listReads().length;
  view.change({ ...all, window: { hours: 168 } });
  expect(view.container.textContent).toContain("listed-168");
  expect(pendingWindow(view.container)).toBeUndefined();
  // A read the page must not send.
  await flushReadAhead();
  expect(listReads()).toHaveLength(sent);
});

// Fails if a change to a window that is not in the cache, made on a later page of the list, drops
// the list for the loading state instead of keeping that page, marked as old and closed to input,
// or if the new window's read asks for any page but its first; or if a move to the next page of
// the same window marks the old page as a pending window instead of showing the loading state.
test("with no experiment chosen, a window change from a later page keeps that page until the new list comes", async () => {
  const all: Selection = { scope: { kind: "all" }, window: { hours: 24 } };
  const window = { from: "2026-01-07T12:00:00.000Z", to: "2026-01-08T00:00:00.000Z" };
  const custom = (url: URL) =>
    url.pathname === listRead && url.searchParams.get("from") === window.from;
  const view = page.open(all);
  try {
    await until(
      'view.container.textContent to match "listed-24"',
      () => view.container.textContent?.includes("listed-24") === true
    );
    const later = (url: URL) => url.pathname === listRead && url.searchParams.get("offset") !== "0";
    page.hold(later);
    fireEvent.click(within(view.container).getByRole("button", { name: "Next" }));
    await until("the next page's read to start", () => page.sent.find(later));
    expect(pendingWindow(view.container)).toBeUndefined();
    expect(view.container.querySelector(loadingSelector)?.textContent).toBe("Loading experiments…");
    page.release();
    await until(
      'view.container.textContent to match "listed-24-later"',
      () => view.container.textContent?.includes("listed-24-later") === true
    );
    page.hold(custom);
    view.change({ ...all, window });
    expect(view.container.querySelector(loadingSelector)?.textContent).toBeUndefined();
    expect(view.container.textContent).toContain("listed-24-later");
    expect(pendingWindow(view.container)).toBe(windowKey(window));
    const drawn = view.container.querySelector("main section");
    expect(Boolean(drawn?.closest("[inert]"))).toBe(true);
    const request = await until("the custom list read to start", () => page.sent.find(custom));
    expect(request.searchParams.get("offset")).toBe("0");
    page.release();
    await until(
      'view.container.textContent to match "listed-12"',
      () => view.container.textContent?.includes("listed-12") === true
    );
    expect(view.container.textContent).not.toContain("listed-24-later");
    expect(pendingWindow(view.container)).toBeUndefined();
  } finally {
    view.unmount();
    page.release();
  }
});
