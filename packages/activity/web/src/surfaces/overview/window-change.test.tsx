import { afterAll, expect, test } from "bun:test";
import { overviewFixture } from "../../../../server/surfaces/overview/claims-fixture";
import { overviewSchema } from "../../../../server/surfaces/overview/contract";
import type { Selection } from "../../../../shared/contract";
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
const f = await overviewFixture();
const { render, waitFor } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the page loads after the registration.
const surface = (await import("./index")).default;
// The fixture answers every read. Its Overview answer counts the window's hours as its issues, so
// the page's `data-issue-count` names the window whose data the page shows.
const page = windowPage(render, surface, async (url) => {
  const { status, body } = await f.get(url.pathname, {
    from: null,
    to: null,
    ...Object.fromEntries(url.searchParams),
  });
  const hours = url.searchParams.get("hours");
  if (url.pathname !== "/api/overview" || status !== 200 || !hours)
    return Response.json(body, { status });
  const overview = overviewSchema.parse(body);
  overview.activity.issues = Number(hours);
  return Response.json(overview);
});
afterAll(() => f.close());

// Each test reads its own root, so a read another test left on its way does not count here.
const at = (root: string, hours: 24 | 168): Selection => ({
  scope: { kind: "roots", roots: [root] },
  window: { hours },
});
/** The window whose data the page shows, in hours, or undefined when it shows no Overview. */
const shown = (container: HTMLElement) =>
  container.querySelector("main[data-overview-ready]")?.getAttribute("data-issue-count");
/** Whether the page's `main` says it is busy, or undefined when it shows no Overview. */
const busy = (container: HTMLElement) =>
  container.querySelector("main[data-overview-ready]")?.getAttribute("aria-busy");
const overviews = (urls: readonly URL[], root: string, hours: string) =>
  readsOf(urls, "/api/overview", "root", root).filter(
    (url) => url.searchParams.get("hours") === hours
  );
/** The windows of the check-in reads of `root`, in hours: the check-in reads the exact window. */
const checkins = (urls: readonly URL[], root: string) =>
  readsOf(urls, "/api/overview/checkin", "root", root).map(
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
  await waitFor(() => expect(checkins(page.answered, root)).toEqual([24, 168]), readWait);
  await waitFor(() => expect(view.client.isFetching()).toBe(0), readWait);
}

// Fails if the page reads the other offered window before its own answer is on the page, never,
// or more than once, or leaves out that window's check-in, which the page shows with it.
test(
  "after its first answer, the Overview reads the 7-day window and its check-in ahead, once",
  async () => {
    page.hold((url) => url.searchParams.get("root") === "DEMO-1");
    const view = page.open(at("DEMO-1", 24));
    await waitFor(() => expect(overviews(page.sent, "DEMO-1", "24")).toHaveLength(1), readWait);
    // A read the page must not send while its first answer is held.
    await pause(100);
    expect(overviews(page.sent, "DEMO-1", "168")).toEqual([]);
    page.release();
    await waitFor(() => expect(shown(view.container)).toBe("24"), readWait);
    await readAhead(view, "DEMO-1");
    // A second read ahead the page must not send.
    await pause(200);
    expect(overviews(page.sent, "DEMO-1", "168")).toHaveLength(1);
    expect(overviews(page.sent, "DEMO-1", "24")).toHaveLength(1);
    expect(checkins(page.sent, "DEMO-1")).toEqual([24, 168]);
  },
  readTestMs
);

// Fails if a change to a window read ahead waits for a read, or sends one.
test(
  "a change to the window read ahead shows its data at once, with no read",
  async () => {
    const view = page.open(at("DEMO-2", 24));
    await readAhead(view, "DEMO-2");
    const before = readsOf(page.sent, "/api/overview", "root", "DEMO-2").length;
    view.change(at("DEMO-2", 168));
    expect(shown(view.container)).toBe("168");
    expect(pendingWindow(view.container)).toBeUndefined();
    // The check-in is on the page with the Overview: its figures are drawn.
    expect(view.container.querySelector('[data-figure="openPulls"]') !== null).toBe(true);
    // A read the page must not send.
    await pause(200);
    expect(readsOf(page.sent, "/api/overview", "root", "DEMO-2")).toHaveLength(before);
    expect(checkins(page.sent, "DEMO-2")).toEqual([24, 168]);
  },
  readTestMs
);

// Fails if the page lets the answers read ahead go from the cache while the reader stays on one
// window for more than 5 minutes: a change after that would wait for a read.
test(
  "a window read ahead stays ready while the reader stays on another for 5 minutes",
  async () => {
    const view = page.open(at("DEMO-6", 24));
    await readAhead(view, "DEMO-6");
    timers.passFiveMinutes();
    const before = page.sent.length;
    view.change(at("DEMO-6", 168));
    expect(shown(view.container)).toBe("168");
    expect(pendingWindow(view.container)).toBeUndefined();
    // A read the page must not send.
    await pause(200);
    expect(readsOf(page.sent.slice(before), "/api/overview", "root", "DEMO-6")).toEqual([]);
    expect(checkins(page.sent, "DEMO-6")).toEqual([24, 168]);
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
      (url) => url.searchParams.get("root") === "DEMO-3" && url.searchParams.get("hours") === "168"
    );
    const view = page.open(at("DEMO-3", 24));
    await waitFor(() => expect(shown(view.container)).toBe("24"), readWait);
    await waitFor(() => expect(overviews(page.sent, "DEMO-3", "168")).toHaveLength(1), readWait);
    view.change(at("DEMO-3", 168));
    expect(shown(view.container)).toBe("24");
    expect(busy(view.container)).toBe("true");
    const status = view.container.querySelector("[data-window-pending]")?.getAttribute("role");
    expect(status).toBe("status");
    expect(pendingWindow(view.container)).toBe("168");
    page.release();
    await waitFor(() => expect(shown(view.container)).toBe("168"), readWait);
    await waitFor(() => expect(pendingWindow(view.container)).toBeUndefined(), readWait);
    expect(busy(view.container)).toBeNull();
    expect(checkins(page.answered, "DEMO-3")).toEqual([24, 168]);
  },
  readTestMs
);

// Fails if the change ends while the new window's check-in is still loading, when the new window's
// Overview comes from another generation than the old one's, so its check-in has no stand-in.
test(
  "a change to a window of a newer generation stays pending until its check-in comes",
  async () => {
    page.hold(
      (url) => url.searchParams.get("root") === "DEMO-7" && url.searchParams.get("hours") === "168"
    );
    const view = page.open(at("DEMO-7", 24));
    await waitFor(() => expect(checkins(page.answered, "DEMO-7")).toEqual([24]), readWait);
    await waitFor(() => expect(overviews(page.sent, "DEMO-7", "168")).toHaveLength(1), readWait);
    const old = f.generation();
    await f.republish();
    expect(f.generation()).not.toBe(old);
    view.change(at("DEMO-7", 168));
    expect(pendingWindow(view.container)).toBe("168");
    // The 7-day Overview comes, of the new generation; its check-in is held.
    page.release();
    page.hold((url) => url.pathname === "/api/overview/checkin");
    await waitFor(() => expect(shown(view.container)).toBe("168"), readWait);
    await waitFor(() => expect(checkins(page.sent, "DEMO-7")).toEqual([24, 168]), readWait);
    const checkin = readsOf(page.sent, "/api/overview/checkin", "root", "DEMO-7").at(-1);
    expect(checkin?.searchParams.get("generation")).toBe(f.generation());
    expect(pendingWindow(view.container)).toBe("168");
    expect(busy(view.container)).toBe("true");
    page.release();
    await waitFor(() => expect(pendingWindow(view.container)).toBeUndefined(), readWait);
    expect(busy(view.container)).toBeNull();
    expect(checkins(page.answered, "DEMO-7")).toEqual([24, 168]);
  },
  readTestMs
);

// Fails if a scope change leaves the old scope's read ahead on its way, or starts the rest of it:
// the check-in of the window read ahead, after its Overview comes.
test(
  "a change of scope cancels the old scope's read ahead and starts none of it after",
  async () => {
    page.hold(
      (url) => url.searchParams.get("root") === "DEMO-8" && url.searchParams.get("hours") === "168"
    );
    const view = page.open(at("DEMO-8", 24));
    await waitFor(() => expect(overviews(page.sent, "DEMO-8", "168")).toHaveLength(1), readWait);
    const [ahead] = overviews(page.sent, "DEMO-8", "168");
    expect(ahead && page.signals.get(ahead)?.aborted).toBe(false);
    view.change(at("DEMO-9", 24));
    expect(ahead && page.signals.get(ahead)?.aborted).toBe(true);
    page.release();
    await waitFor(() => expect(shown(view.container)).toBe("24"), readWait);
    await readAhead(view, "DEMO-9");
    // A read of the old scope the page must not send.
    await pause(200);
    expect(checkins(page.sent, "DEMO-8")).toEqual([24]);
    expect(overviews(page.answered, "DEMO-8", "168")).toEqual([]);
  },
  readTestMs
);

// Fails if the page keeps the old content when the scope changes: it would show one scope's data
// under another scope's name.
test(
  "a change of scope shows the loading state, not the old scope's content",
  async () => {
    page.hold((url) => url.searchParams.get("root") === "DEMO-5");
    const view = page.open(at("DEMO-4", 24));
    await waitFor(() => expect(shown(view.container)).toBe("24"), readWait);
    view.change(at("DEMO-5", 24));
    expect(shown(view.container)).toBeUndefined();
    expect(pendingWindow(view.container)).toBeUndefined();
    expect(view.container.querySelector('.loading[role="status"]') !== null).toBe(true);
    page.release();
    await waitFor(() => expect(shown(view.container)).toBe("24"), readWait);
    // The page's last reads, the read ahead, come before the file's afterAll removes the DOM.
    await readAhead(view, "DEMO-5");
  },
  readTestMs
);
