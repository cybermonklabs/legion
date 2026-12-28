import { afterAll, expect, test } from "bun:test";
import { overviewFixture } from "../../../../server/surfaces/overview/claims-fixture";
import { overviewSchema } from "../../../../server/surfaces/overview/contract";
import type { Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";
import { pause, readsOf, windowPage } from "../../../test/window-change";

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
const content = (container: HTMLElement) => container.querySelector("main[data-overview-ready]");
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

// Fails if the page reads the other offered window before its own answer is on the page, never,
// or more than once, or leaves out that window's check-in, which the page shows with it.
test("after its first answer, the Overview reads the 7-day window and its check-in ahead, once", async () => {
  page.hold((url) => url.searchParams.get("root") === "DEMO-1");
  const view = page.open(at("DEMO-1", 24));
  await waitFor(() => expect(overviews(page.sent, "DEMO-1", "24")).toHaveLength(1));
  await pause(100);
  expect(overviews(page.sent, "DEMO-1", "168")).toEqual([]);
  page.release();
  await waitFor(() => expect(content(view.container)?.getAttribute("data-issue-count")).toBe("24"));
  await waitFor(() => expect(checkins(page.answered, "DEMO-1")).toEqual([24, 168]));
  await pause(200);
  expect(overviews(page.sent, "DEMO-1", "168")).toHaveLength(1);
  expect(checkins(page.sent, "DEMO-1")).toEqual([24, 168]);
});

// Fails if a change to a window read ahead waits for a read, or sends one.
test("a change to the window read ahead shows its data at once, with no read", async () => {
  const view = page.open(at("DEMO-2", 24));
  await waitFor(() => expect(checkins(page.answered, "DEMO-2")).toEqual([24, 168]));
  // The answer of the last read ahead reaches the cache after its response.
  await pause(100);
  const before = readsOf(page.sent, "/api/overview", "root", "DEMO-2").length;
  view.change(at("DEMO-2", 168));
  expect(content(view.container)?.getAttribute("data-issue-count")).toBe("168");
  expect(view.container.querySelector("[data-window-pending]")).toBeNull();
  expect(view.container.textContent).not.toContain("Loading…");
  await pause(200);
  expect(readsOf(page.sent, "/api/overview", "root", "DEMO-2")).toHaveLength(before);
  expect(checkins(page.sent, "DEMO-2")).toEqual([24, 168]);
});

// Fails if a change whose answer is not ready blanks the page, shows the old window's data as the
// new one, or keeps the pending state after the new data are on the page.
test("a change whose answer is not ready keeps the old content, marked as old, until it comes", async () => {
  page.hold(
    (url) => url.searchParams.get("root") === "DEMO-3" && url.searchParams.get("hours") === "168"
  );
  const view = page.open(at("DEMO-3", 24));
  await waitFor(() => expect(content(view.container)?.getAttribute("data-issue-count")).toBe("24"));
  await waitFor(() => expect(overviews(page.sent, "DEMO-3", "168")).toHaveLength(1));
  view.change(at("DEMO-3", 168));
  const old = content(view.container);
  expect(old?.getAttribute("data-issue-count")).toBe("24");
  expect(old?.getAttribute("aria-busy")).toBe("true");
  const pending = view.container.querySelector("[data-window-pending]");
  expect(pending?.getAttribute("role")).toBe("status");
  expect(pending?.textContent).toContain("7-day window");
  page.release();
  await waitFor(() =>
    expect(content(view.container)?.getAttribute("data-issue-count")).toBe("168")
  );
  await waitFor(() => expect(view.container.querySelector("[data-window-pending]")).toBeNull());
  expect(content(view.container)?.hasAttribute("aria-busy")).toBe(false);
  expect(checkins(page.answered, "DEMO-3")).toEqual([24, 168]);
});

// Fails if the page keeps the old content when the scope changes: it would show one scope's data
// under another scope's name.
test("a change of scope shows the loading state, not the old scope's content", async () => {
  page.hold((url) => url.searchParams.get("root") === "DEMO-5");
  const view = page.open(at("DEMO-4", 24));
  await waitFor(() => expect(content(view.container)).not.toBeNull());
  view.change(at("DEMO-5", 24));
  expect(content(view.container)).toBeNull();
  expect(view.container.querySelector("[data-window-pending]")).toBeNull();
  expect(view.container.querySelector(".loading")?.textContent).toBe("Loading Overview…");
  page.release();
  await waitFor(() => expect(content(view.container)).not.toBeNull());
  // React runs the unmount's passive work on a later task; it needs the DOM, which the file's
  // afterAll removes, so the test lets that task run first.
  await pause(50);
});
