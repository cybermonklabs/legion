import { afterAll, expect, test } from "bun:test";
import { QueryClientProvider, timeoutManager } from "@tanstack/react-query";
import { checkinSchema } from "../../../../server/surfaces/overview/checkin/contract";
import { fixtureCut, overviewFixture } from "../../../../server/surfaces/overview/claims-fixture";
import { overviewSchema } from "../../../../server/surfaces/overview/contract";
import { type Selection, selectionParams } from "../../../../shared/contract";
import {
  apiRoutes,
  contentWindowAttribute,
  loadingSelector,
  pendingAttribute,
  type ReadTag,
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
import { activityQueryClient } from "../../query-client";
import { createSurfaceRegistry } from "../../routes";
import { overviewFirstRead } from "./first-read";

// Before the page makes a query client: an answer that no page observes goes after 5 minutes.
const timers = browserQueryTimers();
const f = await overviewFixture();
const { render, until, fireEvent, nativeFetch } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the page loads after the registration.
const { default: surface } = await import("./index");
const { App } = await import("../../app");
const overviewPath = overviewFirstRead.read(at("DEMO-1", 24), new URLSearchParams()).path;
// The fixture answers every read. Its Overview answer counts the window's hours as its issues, so
// the page's `data-issue-count` names the window whose data the page shows.
const page = windowPage({ render, nativeFetch }, surface, async (url) => {
  const { status, body } = await f.get(url.pathname, {
    from: null,
    to: null,
    ...Object.fromEntries(url.searchParams),
  });
  const hours = url.searchParams.get("hours");
  if (url.pathname === apiRoutes.overviewCheckin && status === 200) {
    const checkin = checkinSchema.parse(body);
    checkin.checkpoint.at = url.searchParams.get("from") ?? expect.unreachable();
    return Response.json(checkin);
  }
  if (url.pathname !== overviewPath || status !== 200 || !hours)
    return Response.json(body, { status });
  const overview = overviewSchema.parse(body);
  overview.activity.issues = Number(hours);
  return Response.json(overview);
});
afterAll(() => f.close());

// Each test reads its own root, so a read another test left on its way does not count here.
function at(root: string, hours: 24 | 168): Selection {
  const offered = offeredSelections({ kind: "roots", roots: [root] });
  return (
    offered.find(({ window }) => "hours" in window && window.hours === hours) ??
    expect.unreachable()
  );
}
/** The window whose data the page shows, in hours, or undefined when it shows no Overview. */
const shown = (container: HTMLElement) =>
  container.querySelector(`main[${contentWindowAttribute}]`)?.getAttribute("data-issue-count");
/** Whether the page's `main` says it is busy, or undefined when it shows no Overview. */
const busy = (container: HTMLElement) =>
  container.querySelector(`main[${contentWindowAttribute}]`)?.getAttribute("aria-busy");
const overviews = (urls: readonly URL[], root: string, hours: string) =>
  readsOf(urls, overviewPath, "root", root).filter(
    (url) => url.searchParams.get("hours") === hours
  );
/** The windows of the check-in reads of `root`, in hours: the check-in reads the exact window. */
const checkins = (urls: readonly URL[], root: string) =>
  readsOf(urls, apiRoutes.overviewCheckin, "root", root).map(
    (url) =>
      (Date.parse(url.searchParams.get("to") ?? "") -
        Date.parse(url.searchParams.get("from") ?? "")) /
      3_600_000
  );
/**
 * Waits until the page at `root` over 24 hours has read the 7-day window ahead and drawn what came:
 * its own check-in and the one read ahead are answered, and no read is on its way.
 */
async function readAhead(view: WindowView, root: string) {
  await until("checkins(page.answered, root) to match [24, 168]", () =>
    Bun.deepEquals(checkins(page.answered, root), [24, 168])
  );
  await until("view.client.isFetching() to match 0", () => view.client.isFetching() === 0);
}

// Fails if the page reads the other offered window before its own answer is on the page, never,
// or more than once, or leaves out that window's check-in, which the page shows with it.
test("after its first answer, the Overview reads the 7-day window and its check-in ahead, once", async () => {
  page.hold((url) => url.searchParams.get("root") === "DEMO-1");
  const view = page.open(at("DEMO-1", 24));
  await until(
    'overviews(page.sent, "DEMO-1", "24") to match 1',
    () => overviews(page.sent, "DEMO-1", "24").length === 1
  );
  // A read the page must not send while its first answer is held.
  await flushReadAhead();
  expect(overviews(page.sent, "DEMO-1", "168")).toEqual([]);
  page.release();
  await until('shown(view.container) to match "24"', () => shown(view.container) === "24");
  await readAhead(view, "DEMO-1");
  // A second read ahead the page must not send.
  await flushReadAhead();
  expect(overviews(page.sent, "DEMO-1", "168")).toHaveLength(1);
  expect(overviews(page.sent, "DEMO-1", "24")).toHaveLength(1);
  expect(checkins(page.sent, "DEMO-1")).toEqual([24, 168]);
});

// Fails if a change to a window read ahead waits for a read, or sends one.
test("a change to the window read ahead shows its data at once, with no read", async () => {
  const view = page.open(at("DEMO-2", 24));
  await readAhead(view, "DEMO-2");
  const before = readsOf(page.sent, overviewPath, "root", "DEMO-2").length;
  view.change(at("DEMO-2", 168));
  expect(shown(view.container)).toBe("168");
  expect(pendingWindow(view.container)).toBeUndefined();
  const figure = view.container.querySelector('[data-figure="checkpoint"] time');
  expect(figure?.getAttribute("dateTime")).toBe(new Date(fixtureCut.from).toISOString());
  // A read the page must not send.
  await flushReadAhead();
  expect(readsOf(page.sent, overviewPath, "root", "DEMO-2")).toHaveLength(before);
  expect(checkins(page.sent, "DEMO-2")).toEqual([24, 168]);
});

// Fails if the page lets the answers read ahead go from the cache while the reader stays on one
// window for more than 5 minutes: a change after that would wait for a read.
test("a window read ahead stays ready while the reader stays on another for 5 minutes", async () => {
  const view = page.open(at("DEMO-6", 24));
  await readAhead(view, "DEMO-6");
  timers.moveClock(300_000);
  const before = page.sent.length;
  view.change(at("DEMO-6", 168));
  expect(shown(view.container)).toBe("168");
  expect(pendingWindow(view.container)).toBeUndefined();
  await until(
    "the stale Overview to refresh",
    () => overviews(page.answered, "DEMO-6", "168").length === 2
  );
  const refreshed = readsOf(page.sent.slice(before), overviewPath, "root", "DEMO-6");
  expect(refreshed.map((url) => page.tags.get(url)?.role)).toEqual(["refresh"]);
});

// Fails if a change whose answer is not ready blanks the page, shows the old window's data as the
// new one, has a pending status that names another window than the one chosen, or keeps the
// pending state after the new data are on the page.
test("a change whose answer is not ready keeps the old content, marked as old, until it comes", async () => {
  page.hold(
    (url) => url.searchParams.get("root") === "DEMO-3" && url.searchParams.get("hours") === "168"
  );
  const view = page.open(at("DEMO-3", 24));
  await until('shown(view.container) to match "24"', () => shown(view.container) === "24");
  await until(
    'overviews(page.sent, "DEMO-3", "168") to match 1',
    () => overviews(page.sent, "DEMO-3", "168").length === 1
  );
  view.change(at("DEMO-3", 168));
  expect(shown(view.container)).toBe("24");
  expect(busy(view.container)).toBe("true");
  const disclosure = view.container.querySelector("main details > summary");
  expect(Boolean(disclosure?.closest("[inert]"))).toBe(true);
  const status = view.container.querySelector(`[${pendingAttribute}]`)?.getAttribute("role");
  expect(status).toBe("status");
  expect(pendingWindow(view.container)).toBe(windowKey(at("DEMO-3", 168).window));
  page.release();
  await until('shown(view.container) to match "168"', () => shown(view.container) === "168");
  await until(
    "pendingWindow(view.container) to clear",
    () => pendingWindow(view.container) === undefined
  );
  expect(busy(view.container)).toBeNull();
  expect(checkins(page.answered, "DEMO-3")).toEqual([24, 168]);
});

test.each([
  { root: "DEMO-10", generation: "same", publish: false },
  { root: "DEMO-7", generation: "newer", publish: true },
])(
  "a $generation generation check-in keeps the old content window while pending",
  async ({ root, publish }) => {
    const first = at(root, 24);
    const next = at(root, 168);
    page.hold(
      (url) => url.searchParams.get("root") === root && url.searchParams.get("hours") === "168"
    );
    const view = page.open(first);
    await until("the first check-in to finish", () =>
      Bun.deepEquals(checkins(page.answered, root), [24])
    );
    await until(
      "the longer Overview request to start",
      () => overviews(page.sent, root, "168").length === 1
    );
    const old = f.generation();
    if (publish) await f.republish();
    expect(f.generation() !== old).toBe(publish);
    view.change(next);
    expect(pendingWindow(view.container)).toBe(windowKey(next.window));
    page.release();
    page.hold((url) => url.pathname === apiRoutes.overviewCheckin);
    await until("the longer Overview data to draw", () => shown(view.container) === "168");
    await until("the longer check-in request to start", () =>
      Bun.deepEquals(checkins(page.sent, root), [24, 168])
    );
    const checkin = readsOf(page.sent, apiRoutes.overviewCheckin, "root", root).at(-1);
    expect(checkin?.searchParams.get("generation")).toBe(f.generation());
    expect(pendingWindow(view.container)).toBe(windowKey(next.window));
    expect(busy(view.container)).toBe("true");
    expect(view.container.querySelector("main")?.getAttribute(contentWindowAttribute)).toBe(
      windowKey(first.window)
    );
    page.release();
    await until("the pending marker to clear", () => pendingWindow(view.container) === undefined);
    expect(busy(view.container)).toBeNull();
    expect(view.container.querySelector("main")?.getAttribute(contentWindowAttribute)).toBe(
      windowKey(next.window)
    );
    expect(checkins(page.answered, root)).toEqual([24, 168]);
  }
);

// Fails if a scope change leaves the old scope's read ahead on its way, or starts the rest of it:
// the check-in of the window read ahead, after its Overview comes.
test("a change of scope cancels the old scope's read ahead and starts none of it after", async () => {
  page.hold(
    (url) => url.searchParams.get("root") === "DEMO-8" && url.searchParams.get("hours") === "168"
  );
  const view = page.open(at("DEMO-8", 24));
  await until(
    'overviews(page.sent, "DEMO-8", "168") to match 1',
    () => overviews(page.sent, "DEMO-8", "168").length === 1
  );
  const [ahead] = overviews(page.sent, "DEMO-8", "168");
  expect(ahead && page.signals.get(ahead)?.aborted).toBe(false);
  view.change(at("DEMO-9", 24));
  expect(ahead && page.signals.get(ahead)?.aborted).toBe(true);
  page.release();
  await until('shown(view.container) to match "24"', () => shown(view.container) === "24");
  await readAhead(view, "DEMO-9");
  // A read of the old scope the page must not send.
  await flushReadAhead();
  expect(checkins(page.sent, "DEMO-8")).toEqual([24]);
  expect(overviews(page.answered, "DEMO-8", "168")).toEqual([]);
});

// Fails if the page keeps the old content when the scope changes: it would show one scope's data
// under another scope's name.
test("a change of scope shows the loading state, not the old scope's content", async () => {
  page.hold((url) => url.searchParams.get("root") === "DEMO-5");
  const view = page.open(at("DEMO-4", 24));
  await until('shown(view.container) to match "24"', () => shown(view.container) === "24");
  view.change(at("DEMO-5", 24));
  expect(shown(view.container)).toBeUndefined();
  expect(pendingWindow(view.container)).toBeUndefined();
  expect(view.container.querySelector(loadingSelector) !== null).toBe(true);
  page.release();
  await until('shown(view.container) to match "24"', () => shown(view.container) === "24");
  // The page's last reads, the read ahead, come before the file's afterAll removes the DOM.
  await readAhead(view, "DEMO-5");
});

test("a change before the first check-in keeps the target pending", async () => {
  const root = "DEMO-14";
  const target = at(root, 168);
  page.hold((url) => url.pathname === apiRoutes.overviewCheckin);
  const view = page.open(at(root, 24));
  await until("checkins(page.sent, root) to match [24]", () =>
    Bun.deepEquals(checkins(page.sent, root), [24])
  );
  view.change(target);
  await until("checkins(page.sent, root) to match [24, 168]", () =>
    Bun.deepEquals(checkins(page.sent, root), [24, 168])
  );
  expect(pendingWindow(view.container)).toBe(windowKey(target.window));
  expect(busy(view.container)).toBe("true");
  page.release();
  await until(
    "pendingWindow(view.container) to clear",
    () => pendingWindow(view.container) === undefined
  );
  expect(shown(view.container)).toBe("168");
});

test("a custom Overview window stays pending with its exact bounds and sends custom reads", async () => {
  const root = "DEMO-15";
  const initial = at(root, 24);
  const window = {
    from: new Date(fixtureCut.to - 12 * 3_600_000).toISOString(),
    to: new Date(fixtureCut.to).toISOString(),
  };
  const view = page.open(initial);
  try {
    await readAhead(view, root);
    page.hold(
      (url) =>
        url.pathname === overviewPath &&
        url.searchParams.get("root") === root &&
        url.searchParams.has("from")
    );
    view.change({ ...initial, window });
    expect(pendingWindow(view.container)).toBe(windowKey(window));
    expect(shown(view.container)).toBe("24");
    const request = await until("the custom Overview read to start", () =>
      readsOf(page.sent, overviewPath, "root", root).find((url) => url.searchParams.has("from"))
    );
    expect([request.searchParams.get("from"), request.searchParams.get("to")]).toEqual([
      window.from,
      window.to,
    ]);
    const tag: ReadTag = { role: "custom", attempt: 1, window: windowKey(window) };
    expect(page.tags.get(request)).toEqual(tag);
    page.release();
    const checkin = await until("the custom Overview check-in to start", () =>
      readsOf(page.sent, apiRoutes.overviewCheckin, "root", root).find(
        (url) => url.searchParams.get("from") === window.from
      )
    );
    expect(page.tags.get(checkin)).toEqual(tag);
    await until(
      "the custom Overview window to draw",
      () => pendingWindow(view.container) === undefined
    );
    expect(view.container.querySelector("main")?.getAttribute(contentWindowAttribute)).toBe(
      windowKey(window)
    );
  } finally {
    view.unmount();
    page.release();
  }
});

test("applying a checkpoint tags the Overview and check-in reads as a press", async () => {
  const selection = at("DEMO-1", 24);
  const checkpoint = "2026-12-23T09:00:00.000Z";
  const originalAddress = location.href;
  history.replaceState(null, "", `${overviewFirstRead.path}?${selectionParams(selection)}`);
  const view = render(
    <QueryClientProvider client={activityQueryClient()}>
      <App registry={createSurfaceRegistry([surface])} />
    </QueryClientProvider>
  );
  try {
    const button = await until("the checkpoint control to draw", () =>
      view.container.querySelector<HTMLButtonElement>("#done button")
    );
    fireEvent.click(button);
    const field = await until("the checkpoint input to open", () =>
      document.querySelector<HTMLInputElement>("form input[type=datetime-local]")
    );
    fireEvent.change(field, { target: { value: checkpoint.slice(0, -1) } });
    fireEvent.submit(field.form ?? expect.unreachable());
    const moved: URL[] = await until("the Overview and check-in to send the new checkpoint", () => {
      const reads = page.sent.filter((url) => url.searchParams.get("since") === checkpoint);
      return reads.length >= 2 ? reads.slice(0, 2) : null;
    });
    expect(moved.map((url) => url.pathname)).toEqual([overviewPath, apiRoutes.overviewCheckin]);
    expect(moved.map((url) => page.tags.get(url))).toEqual([
      { role: "press", attempt: 1, window: windowKey(selection.window) },
      { role: "press", attempt: 1, window: windowKey(selection.window) },
    ]);
  } finally {
    view.unmount();
    history.replaceState(null, "", originalAddress);
  }
});

test("moving the fixture clock twice fires a due timeout once", () => {
  let calls = 0;
  const timer = timeoutManager.setTimeout(() => {
    calls++;
  }, 60_000);
  try {
    timers.moveClock(60_000);
    expect(calls).toBe(1);
    timers.moveClock(60_000);
    expect(calls).toBe(1);
  } finally {
    timeoutManager.clearTimeout(timer);
  }
});
